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
    "proposals",
    "settings",
    "sync",
    "cookies",
    "artifacts",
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
  mxtp skills scope <name> --global | --projects a,b
  mxtp skills import [name | --all]             bring skills found outside Mixtape in
  mxtp skills updates [check | apply <name|--all>] [--json]
  mxtp skills remove <name> [--project P]
  mxtp instructions list [--json]
  mxtp instructions show [global | <project>] [--claude] [--json]
  mxtp instructions set [global | <project>] --file <path|-> [--claude]
  mxtp instructions claude-mode <choice>
  mxtp memory list [--json] | show <name> [--json] | set <name> --file <path|->
  mxtp memory import [name | --all] | remove <name>
  mxtp hooks list [--json] | show <name> [--project P] [--json]
  mxtp hooks enable <name> [--project P] | disable <name> [--project P]
  mxtp hooks remove <name> [--project P] | import [name | --all]
  mxtp mcp list [--json] | remove <name>
  mxtp mcp activity [--q Q] [--server S] [--machine M] [--verdict V] [--json]
                                                  recent gateway activity (paste call_... to look up)
  mxtp mcp secrets list [--json] | set <name> | remove <name>
                                                  set reads the key from stdin or a hidden
                                                  prompt, never from an argument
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
  mxtp cookies launch [--browser B] [--port N] [--url U]
                                                  open a Chromium browser for sink injection
  mxtp cookies list [--domain D] [--json]      what the hub keeps (metadata only)
  mxtp cookies revoke <domain> [--name N --path P]
  mxtp cookies off                             turn cookie sync off and empty the vault
  mxtp cookies revoke-all                      needs your passkey: prints the hub's page
  mxtp artifacts publish <folder|file.html|file.md|file.zip> --slug S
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
  mxtp settings artifacts on|off               turn Artifacts on or off on the hub";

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
pub fn run(io: &mut dyn Io, noun: &str, raw: &[&str]) -> Result<ExitCode, String> {
    let a = Args::parse(raw)?;
    let verb = a.word(0).unwrap_or("");
    match (noun, verb) {
        ("skills", "list" | "") => skills_list(io, &a),
        ("skills", "show") => skills_show(io, &a),
        ("skills", "add") => skills_add(io, &a),
        ("skills", "edit") => skills_edit(io, &a),
        ("skills", "toggle") => skills_toggle(io, &a),
        ("skills", "scope") => skills_scope(io, &a),
        ("skills", "import") => import(io, &a, "skills"),
        ("skills", "updates") => skills_updates(io, &a),
        ("skills", "remove") => skills_remove(io, &a),
        ("instructions", "list" | "") => instructions_list(io, &a),
        ("instructions", "show") => instructions_show(io, &a),
        ("instructions", "set") => instructions_set(io, &a),
        ("instructions", "claude-mode") => {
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
        ("memory", "import") => import(io, &a, "memory"),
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
            a.only(&["--project"])?;
            let name = seg(need(&a, 1, "hook")?, "hook")?;
            let scope = seg(a.value("--project").unwrap_or("global"), "project")?;
            change(
                io,
                &a,
                "DELETE",
                &format!("/api/admin/hooks/{scope}/{name}"),
                None,
            )
        }
        ("hooks", "import") => import(io, &a, "hooks"),
        ("mcp", "list" | "") => mcp_list(io, &a),
        ("mcp", "remove") => {
            a.only(&[])?;
            let name = seg(need(&a, 1, "server")?, "server")?;
            change(io, &a, "DELETE", &format!("/api/admin/mcp/{name}"), None)
        }
        ("mcp", "secrets") => mcp_secrets(io, &a),
        ("mcp", "activity") => mcp_activity(io, &a),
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
    let v = io.call("GET", "/api/admin/cookies", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    let on = v["enabled"].as_bool() == Some(true);
    io.say(&format!(
        "Cookie sync: {}, {} ({} domains kept, {} cookies).",
        if on { "on" } else { "off" },
        text(&v, "mode"),
        v["domains_kept"].as_u64().unwrap_or(0),
        v["cookies_kept"].as_u64().unwrap_or(0)
    ));
    let only = a.value("--domain").map(str::to_ascii_lowercase);
    for d in v["domains"].as_array().into_iter().flatten() {
        let domain = text(d, "domain");
        if only.as_deref().is_some_and(|o| o != domain) {
            continue;
        }
        let mut line = format!(
            "  {domain}: {}, {} cookies",
            text(d, "status").replace('_', " "),
            d["cookies"].as_u64().unwrap_or(0)
        );
        let names: Vec<&str> = d["names"]
            .as_array()
            .into_iter()
            .flatten()
            .filter_map(Value::as_str)
            .collect();
        if !names.is_empty() {
            let _ = write!(line, " ({})", names.join(", "));
        }
        if d["new"].as_bool() == Some(true) {
            line.push_str(", new");
        }
        io.say(&line);
    }
    for m in v["machines"].as_array().into_iter().flatten() {
        io.say(&format!(
            "  machine {}: {}{}{}",
            text(m, "name"),
            text(m, "role"),
            if m["consent_source"].as_bool() == Some(true) {
                ", source consent"
            } else {
                ""
            },
            if m["consent_sink"].as_bool() == Some(true) {
                ", sink consent"
            } else {
                ""
            },
        ));
    }
    Ok(ExitCode::SUCCESS)
}

fn text<'a>(v: &'a Value, key: &str) -> &'a str {
    v.get(key).and_then(Value::as_str).unwrap_or("")
}

fn print_json(io: &mut dyn Io, v: &Value) -> Result<ExitCode, String> {
    io.say(&serde_json::to_string_pretty(v).map_err(|e| e.to_string())?);
    Ok(ExitCode::SUCCESS)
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
    for r in v
        .get("reasons")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        if let Some(r) = r.as_str() {
            io.note(&format!("  needs your passkey: {r}"));
        }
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
    let v = io.call("GET", &path, None)?;
    if a.json() {
        return print_json(io, &v);
    }
    let skills = v
        .get("skills")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    if skills.is_empty() {
        io.say("No skills on the hub yet.");
    }
    for k in &skills {
        let off: Vec<&str> = k["placement"]["agents_off"]
            .as_array()
            .into_iter()
            .flatten()
            .filter_map(Value::as_str)
            .collect();
        let mut line = format!("{}  ({})", text(k, "name"), text(k, "scope"));
        if !off.is_empty() {
            let _ = write!(line, "  off for {}", off.join(", "));
        }
        if let Some(only) = k["placement"]["only_projects"].as_array() {
            let names: Vec<&str> = only.iter().filter_map(Value::as_str).collect();
            let _ = write!(line, "  only in {}", names.join(", "));
        }
        let desc = text(k, "description");
        if !desc.is_empty() {
            let _ = write!(line, "  {desc}");
        }
        io.say(&line);
    }
    Ok(ExitCode::SUCCESS)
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
    let homes: Vec<String> = v
        .get("skills")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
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
    let v = io.call("GET", &path, None)?;
    if a.json() {
        return print_json(io, &v);
    }
    io.say(text(&v, "content").trim_end());
    let files: Vec<&str> = v
        .get("files")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .filter(|f| *f != "SKILL.md")
        .collect();
    if !files.is_empty() {
        io.note(&format!("Other files: {}", files.join(", ")));
    }
    Ok(ExitCode::SUCCESS)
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
        let v = io.call(
            "POST",
            "/api/admin/skills/github",
            Some(&json!({ "repo": source, "target": target, "names": names })),
        )?;
        return saved(io, a, &v);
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
    let v = io.call(
        "PUT",
        &format!("/api/admin/skills/{home}/{name}"),
        Some(&json!({ "content": content, "files": files })),
    )?;
    saved(io, a, &v)
}

fn skills_edit(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--file", "--project", "--public"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let file = a
        .value("--file")
        .ok_or("give the new SKILL.md with --file <path|->")?;
    let content = io.read_text(file)?;
    let home = home_of(io, a, &name)?;
    let v = io.call(
        "PUT",
        &format!("/api/admin/skills/{home}/{name}"),
        Some(&json!({ "content": content })),
    )?;
    saved(io, a, &v)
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
    let v = io.call(
        "POST",
        &format!("/api/admin/skills/{home}/{name}/agents"),
        Some(&json!({ "agent": agent, "on": on })),
    )?;
    saved(io, a, &v)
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
    let v = io.call(
        "POST",
        &format!("/api/admin/skills/{home}/{name}/scope"),
        Some(&json!({ "projects": projects })),
    )?;
    saved(io, a, &v)
}

fn skills_updates(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--all"])?;
    let v = match a.word(1).unwrap_or("check") {
        "check" => io.call("POST", "/api/admin/skills/updates/check", None)?,
        "apply" => {
            let names: Vec<&str> = match (a.word(2), a.flag("--all")) {
                (Some(n), false) => vec![n],
                (None, true) => Vec::new(),
                _ => return Err("say which skill to update, or --all".to_owned()),
            };
            let v = io.call(
                "POST",
                "/api/admin/skills/updates/apply",
                Some(&json!({ "names": names })),
            )?;
            return saved(io, a, &v);
        }
        other => return Err(format!("unknown: mxtp skills updates {other}")),
    };
    if a.json() {
        return print_json(io, &v);
    }
    let items = v
        .get("updates")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    if items.is_empty() {
        io.say("Every tracked skill is up to date.");
    }
    for i in &items {
        let mark = if i["can_apply"].as_bool() == Some(true) {
            "can update"
        } else {
            "review on the hub"
        };
        io.say(&format!(
            "{}  ({})  {}: {}",
            text(i, "name"),
            text(i, "source"),
            text(i, "state"),
            mark
        ));
    }
    Ok(ExitCode::SUCCESS)
}

fn skills_remove(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--project", "--public"])?;
    let name = seg(need(a, 1, "skill")?, "skill")?;
    let home = home_of(io, a, &name)?;
    let v = io.call("DELETE", &format!("/api/admin/skills/{home}/{name}"), None)?;
    saved(io, a, &v)
}

/// `skills|memory|hooks import [name | --all]`.
fn import(io: &mut dyn Io, a: &Args, what: &str) -> Result<ExitCode, String> {
    a.only(&["--all"])?;
    let body = match (a.word(1), a.flag("--all")) {
        (Some(n), false) => json!({ "name": n }),
        (None, true) => json!({}),
        _ => return Err("name one to bring in, or --all".to_owned()),
    };
    let v = io.call("POST", &format!("/api/admin/{what}/import"), Some(&body))?;
    saved(io, a, &v)
}

// ---------------------------------------------------------------- instructions and memory

fn instructions_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let v = io.call("GET", "/api/admin/instructions", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    for i in v
        .get("instructions")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        io.say(&format!("{}  {}", text(i, "scope"), text(i, "file")));
    }
    Ok(ExitCode::SUCCESS)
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
    let v = io.call(
        "GET",
        &format!(
            "/api/admin/instructions/{scope}?file={}",
            instruction_file(a)
        ),
        None,
    )?;
    if a.json() {
        return print_json(io, &v);
    }
    io.say(text(&v, "content").trim_end());
    Ok(ExitCode::SUCCESS)
}

fn instructions_set(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--file", "--claude"])?;
    let scope = seg(a.word(1).unwrap_or("global"), "project")?;
    let file = a
        .value("--file")
        .ok_or("give the new text with --file <path|->")?;
    let content = io.read_text(file)?;
    let v = io.call(
        "PUT",
        &format!("/api/admin/instructions/{scope}"),
        Some(&json!({ "content": content, "file": instruction_file(a) })),
    )?;
    saved(io, a, &v)
}

fn memory_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let v = io.call("GET", "/api/admin/memory", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    for m in v
        .get("memory")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let desc = text(m, "description");
        io.say(&if desc.is_empty() {
            text(m, "file").to_owned()
        } else {
            format!("{}  {desc}", text(m, "file"))
        });
    }
    Ok(ExitCode::SUCCESS)
}

fn memory_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let name = seg(need(a, 1, "note")?, "note")?;
    let v = io.call("GET", &format!("/api/admin/memory/{name}"), None)?;
    if a.json() {
        return print_json(io, &v);
    }
    io.say(text(&v, "content").trim_end());
    Ok(ExitCode::SUCCESS)
}

fn memory_set(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--file"])?;
    let name = seg(need(a, 1, "note")?, "note")?;
    let file = a
        .value("--file")
        .ok_or("give the note's text with --file <path|->")?;
    let content = io.read_text(file)?;
    let v = io.call(
        "PUT",
        &format!("/api/admin/memory/{name}"),
        Some(&json!({ "content": content })),
    )?;
    saved(io, a, &v)
}

// ---------------------------------------------------------------- hooks, MCP, proposals

fn hooks_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let v = io.call("GET", "/api/admin/hooks", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    for h in v
        .get("hooks")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let paused = if h.get("enabled").and_then(Value::as_bool) == Some(false) {
            "  (paused)"
        } else {
            ""
        };
        io.say(&format!(
            "{}  ({}){}  {}  {}",
            text(h, "name"),
            text(h, "scope"),
            paused,
            text(h, "event"),
            text(h, "description")
        ));
    }
    Ok(ExitCode::SUCCESS)
}

fn hooks_set_enabled(io: &mut dyn Io, a: &Args, enabled: bool) -> Result<ExitCode, String> {
    a.only(&["--project"])?;
    let name = seg(need(a, 1, "hook")?, "hook")?;
    let scope = seg(a.value("--project").unwrap_or("global"), "project")?;
    change(
        io,
        a,
        "POST",
        &format!("/api/admin/hooks/{scope}/{name}/enabled"),
        Some(&json!({ "enabled": enabled })),
    )
}

fn hooks_show(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--project"])?;
    let name = seg(need(a, 1, "hook")?, "hook")?;
    let scope = seg(a.value("--project").unwrap_or("global"), "project")?;
    let v = io.call("GET", &format!("/api/admin/hooks/{scope}/{name}"), None)?;
    if a.json() {
        return print_json(io, &v);
    }
    for key in ["hook_toml", "run_sh"] {
        if let Some(t) = v.get(key).and_then(Value::as_str) {
            io.say(t.trim_end());
            io.say("");
        }
    }
    for f in v
        .get("files")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        io.say(&format!("--- {}", text(f, "path")));
        io.say(text(f, "content").trim_end());
    }
    Ok(ExitCode::SUCCESS)
}

fn mcp_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let v = io.call("GET", "/api/admin/mcp", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    io.say("mixtape  (built in)");
    for s in v
        .get("local")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        io.say(&format!(
            "{}  (local)  {}",
            text(s, "name"),
            text(s, "command")
        ));
    }
    for s in v
        .get("gateway")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let sent = if s["active_in_signed_update"].as_bool() == Some(true) {
            ""
        } else {
            "  (not sent yet)"
        };
        io.say(&format!("{}  ({}){sent}", text(s, "name"), text(s, "kind")));
    }
    Ok(ExitCode::SUCCESS)
}

fn mcp_activity(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--q", "--server", "--machine", "--verdict"])?;
    let mut qs = Vec::new();
    for (flag, key) in [
        ("--q", "q"),
        ("--server", "server"),
        ("--machine", "machine"),
        ("--verdict", "verdict"),
    ] {
        if let Some(val) = a.value(flag) {
            qs.push(format!("{key}={}", pct_encode(val)));
        }
    }
    let path = if qs.is_empty() {
        "/api/admin/mcp/activity".to_owned()
    } else {
        format!("/api/admin/mcp/activity?{}", qs.join("&"))
    };
    let v = io.call("GET", &path, None)?;
    if a.json() {
        return print_json(io, &v);
    }
    let entries = v
        .get("entries")
        .and_then(Value::as_array)
        .map_or_default(Vec::as_slice);
    if entries.is_empty() {
        io.say("No matching gateway activity.");
        return Ok(ExitCode::SUCCESS);
    }
    for e in entries {
        let call_ref = e.get("call_ref").and_then(Value::as_str).unwrap_or("-");
        let machine = e.get("machine").and_then(Value::as_str).unwrap_or("-");
        let server = e.get("server").and_then(Value::as_str).unwrap_or("-");
        let tool = e
            .get("tool")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
            .unwrap_or("-");
        let verdict = e.get("verdict").and_then(Value::as_str).unwrap_or_else(|| {
            if e.get("allowed").and_then(Value::as_bool).unwrap_or(false) {
                "allowed"
            } else {
                "denied"
            }
        });
        let dur = e
            .get("duration_ms")
            .and_then(Value::as_u64)
            .map_or_else(String::new, |ms| format!(" ({ms}ms)"));
        let reason = e.get("reason").and_then(Value::as_str).unwrap_or("");
        if reason.is_empty() {
            io.say(&format!(
                "{call_ref}\t{machine}\t{server}.{tool}\t{verdict}{dur}"
            ));
        } else {
            io.say(&format!(
                "{call_ref}\t{machine}\t{server}.{tool}\t{verdict}{dur}\t{reason}"
            ));
        }
    }
    Ok(ExitCode::SUCCESS)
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
        "list" => {
            let v = io.call("GET", "/api/admin/mcp/secrets", None)?;
            if a.json() {
                return print_json(io, &v);
            }
            let names: Vec<&str> = v
                .get("secrets")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .filter_map(Value::as_str)
                .collect();
            if names.is_empty() {
                io.say("No keys in the hub's keystore.");
            }
            for n in names {
                io.say(n);
            }
            Ok(ExitCode::SUCCESS)
        }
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
            if a.json() {
                return print_json(io, &v);
            }
            io.say(text(&v, "message"));
            Ok(ExitCode::SUCCESS)
        }
        "remove" => {
            let name = seg(need(a, 2, "key")?, "key")?;
            let v = io.call("DELETE", &format!("/api/admin/mcp/secrets/{name}"), None)?;
            if a.json() {
                return print_json(io, &v);
            }
            io.say(&format!("Removed the key {name} from the hub's keystore."));
            Ok(ExitCode::SUCCESS)
        }
        other => Err(format!("unknown: mxtp mcp secrets {other}")),
    }
}

fn proposals_list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let v = io.call("GET", "/api/admin/proposals", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    let list = v
        .get("proposals")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    if list.is_empty() {
        io.say("Nothing waiting from your machines.");
    }
    for p in &list {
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
        io.say(&line);
    }
    Ok(ExitCode::SUCCESS)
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
    let yes = |k: &str| {
        if v[k].as_bool() == Some(true) {
            "on"
        } else {
            "off"
        }
    };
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
    let v = io.call("GET", "/api/admin/sync", None)?;
    if a.json() {
        return print_json(io, &v);
    }
    let live = v["live"].as_bool() == Some(true);
    io.say(&if !live && v["paused"].as_bool() == Some(true) {
        "Background sync: paused".to_owned()
    } else if !live {
        "Background sync: off".to_owned()
    } else if v["never_expires"].as_bool() == Some(true) {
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
        io.say(text(&v, "unlock"));
    }
    Ok(ExitCode::SUCCESS)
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
                vec!["import", "--all"],
                vec![],
                "POST",
                "/api/admin/skills/import",
                Some(json!({})),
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
}
