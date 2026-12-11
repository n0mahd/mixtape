//! Subagent definitions: `<knowledge>/agents/<name>.md` in the store (decision 0028) and
//! the ones in agents' own folders that aren't in Mixtape yet (`~/.claude/agents/*.md`,
//! `~/.codex/agents/*.toml`, `~/.config/opencode/agents/*.md`, `~/.grok/agents/*.md`).
//!
//! A stored definition is one markdown file with a YAML frontmatter block holding at least
//! `name` (the file's name without `.md`) and `description`, then the prompt. The store
//! format is Claude Code's (`crates/mixtape-harness/HARNESSES.md`); outside subagents from
//! Codex (`.toml`) and `OpenCode` (`.md`) are converted through
//! [`mixtape_harness::commands::to_store`] when brought in, and all outside reads use
//! symlink-refusing bounded helpers (`crate::safe_path`).

use std::collections::BTreeSet;
use std::fs;
use std::io::Read as _;
use std::path::{Path, PathBuf};

use cap_std::ambient_authority;
use cap_std::fs::Dir;
use mixtape_core::catalog::secret::secret_line;
use mixtape_core::catalog::{DefKind, Keep, KeepKind, split_frontmatter};
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_harness::commands::{self, Format, Rendered};

/// The store folder, inside the knowledge repo.
pub const DIR: &str = "agents";
/// The biggest definition Mixtape reads, saves or brings in.
pub const MAX_BYTES: u64 = 256 * 1024;
/// Definitions listed from any one folder.
const MAX_ENTRIES: usize = 500;

/// `<name>.md`, exactly as mxtp counts a definition (lowercase extension).
fn is_md(file: &str) -> bool {
    Path::new(file).extension().is_some_and(|e| e == "md")
}

/// A definition's file inside the knowledge repo.
#[must_use]
pub fn rel(name: &Slug) -> String {
    format!("{DIR}/{name}.md")
}

/// What a definition's frontmatter says, for its page.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Header {
    pub description: String,
    /// Every other top-level key (`tools`, `model`, ...), its value as one line of text.
    pub fields: Vec<(String, String)>,
}

fn one_line(v: &serde_yaml_ng::Value) -> String {
    use serde_yaml_ng::Value;
    match v {
        Value::String(s) => s.clone(),
        Value::Bool(b) => b.to_string(),
        Value::Number(n) => n.to_string(),
        Value::Null => String::new(),
        Value::Sequence(items) if items.iter().all(|i| !i.is_mapping() && !i.is_sequence()) => {
            items.iter().map(one_line).collect::<Vec<_>>().join(", ")
        }
        other => serde_yaml_ng::to_string(other)
            .unwrap_or_default()
            .split_whitespace()
            .collect::<Vec<_>>()
            .join(" "),
    }
}

/// Checks a definition's text before it is saved or brought in, as `<name>.md`: within
/// [`MAX_BYTES`], no NUL, a frontmatter block that parses as YAML, its `name` equal to
/// `name` and a one-line `description`. `Err` is a sentence for the owner.
///
/// # Errors
/// The first rule the text breaks.
pub fn check(name: &str, text: &str) -> Result<Header, String> {
    if Slug::new(name).is_err() {
        return Err(
            "Name it with lowercase letters, digits and single hyphens, such as code-reviewer (at most 64)."
                .to_owned(),
        );
    }
    if text.len() as u64 > MAX_BYTES {
        return Err(format!(
            "A subagent is at most {} KB; this one is longer.",
            MAX_BYTES / 1024
        ));
    }
    if text.contains('\0') {
        return Err("The text holds a NUL character; subagents are plain text.".to_owned());
    }
    let Ok((Some(fm), _)) = split_frontmatter(text) else {
        return Err(format!(
            "Start it with a frontmatter block: ---, then name: {name} and a description, then ---."
        ));
    };
    let value: serde_yaml_ng::Value = serde_yaml_ng::from_str(fm.0)
        .map_err(|e| format!("The frontmatter isn't valid YAML: {e}."))?;
    let Some(map) = value.as_mapping() else {
        return Err(format!(
            "The frontmatter must be a list of keys, starting with name: {name}."
        ));
    };
    match map.get("name").and_then(serde_yaml_ng::Value::as_str) {
        Some(n) if n == name => {}
        Some(n) => {
            return Err(format!(
                "Its frontmatter name ({n}) must match its file name ({name}.md)."
            ));
        }
        None => return Err(format!("Add name: {name} to the frontmatter.")),
    }
    let description = map
        .get("description")
        .and_then(serde_yaml_ng::Value::as_str)
        .map_or("", str::trim);
    if description.is_empty() {
        return Err(
            "Add a description to the frontmatter: agents read it to decide when to use the subagent."
                .to_owned(),
        );
    }
    let fields = map
        .iter()
        .filter_map(|(k, v)| Some((k.as_str()?.to_owned(), one_line(v))))
        .filter(|(k, _)| k != "name" && k != "description")
        .collect();
    Ok(Header {
        description: description.to_owned(),
        fields,
    })
}

/// [`check`] for bytes read from a file: they must be UTF-8 text.
///
/// # Errors
/// Not UTF-8, or [`check`] refuses it.
pub fn check_bytes(name: &str, bytes: &[u8]) -> Result<(String, Header), String> {
    let text = std::str::from_utf8(bytes)
        .map_err(|_| "It isn't UTF-8 text, so Mixtape can't show or edit it.".to_owned())?;
    let header = check(name, text)?;
    Ok((text.to_owned(), header))
}

/// The text of a new definition.
#[must_use]
pub fn template(name: &str, description: &str) -> String {
    let quoted = serde_json::to_string(description).unwrap_or_else(|_| "\"\"".to_owned());
    format!(
        "---\nname: {name}\ndescription: {quoted}\n---\n\nYou are {name}. Say what this subagent does, step by step, and what it reports back.\n"
    )
}

// ---------------------------------------------------------------- the store

/// One file in `<knowledge>/agents`.
#[derive(Clone, Debug)]
pub struct Stored {
    /// The file name without `.md`.
    pub name: String,
    /// Relative to the knowledge repo.
    pub file: String,
    pub header: Option<Header>,
    /// The prompt after the frontmatter (empty when it can't be read).
    pub body: String,
    /// Why machines skip it or Mixtape can't read it; None when it is fine.
    pub problem: Option<String>,
}

/// Reads one regular file of at most [`MAX_BYTES`] from `dir`, never through a link.
fn read_in(dir: &Dir, file: &str) -> Result<Vec<u8>, String> {
    let meta = dir
        .symlink_metadata(file)
        .map_err(|_| "it is missing".to_owned())?;
    if meta.file_type().is_symlink() {
        return Err("it is a link, so machines skip it".to_owned());
    }
    if !meta.is_file() {
        return Err("it isn't a regular file".to_owned());
    }
    if meta.len() > MAX_BYTES {
        return Err(format!("it is over {} KB", MAX_BYTES / 1024));
    }
    let mut bytes = Vec::new();
    dir.open(file)
        .and_then(|f| f.take(MAX_BYTES + 1).read_to_end(&mut bytes))
        .map_err(|e| e.to_string())?;
    Ok(bytes)
}

fn store_dir(knowledge: &Path) -> Option<Dir> {
    let root = Dir::open_ambient_dir(knowledge, ambient_authority()).ok()?;
    let meta = root.symlink_metadata(DIR).ok()?;
    if !meta.is_dir() {
        return None;
    }
    root.open_dir(DIR).ok()
}

/// Every definition in the store, by name. A link, a name that isn't a slug or text that
/// doesn't [`check`] is listed with its problem, never hidden.
#[must_use]
pub fn list(knowledge: &Path) -> Vec<Stored> {
    let Some(dir) = store_dir(knowledge) else {
        return Vec::new();
    };
    let mut names: Vec<String> = dir
        .entries()
        .into_iter()
        .flatten()
        .flatten()
        .take(MAX_ENTRIES)
        .filter_map(|e| e.file_name().into_string().ok())
        .filter(|n| !n.starts_with('.') && is_md(n))
        .collect();
    names.sort();
    names
        .into_iter()
        .map(|file| {
            let name = file.trim_end_matches(".md").to_owned();
            let mut stored = Stored {
                file: format!("{DIR}/{file}"),
                name: name.clone(),
                header: None,
                body: String::new(),
                problem: None,
            };
            match read_in(&dir, &file).and_then(|b| check_bytes(&name, &b)) {
                Ok((text, header)) => {
                    stored.body = split_frontmatter(&text)
                        .map_or_else(|_| String::new(), |(_, body)| body.to_owned());
                    stored.header = Some(header);
                }
                Err(why) => stored.problem = Some(why),
            }
            stored
        })
        .collect()
}

/// One definition's text, for the editor and for comparing.
///
/// # Errors
/// Missing, a link, too big or not UTF-8.
pub fn read(knowledge: &Path, name: &Slug) -> Result<String, String> {
    let dir = store_dir(knowledge).ok_or_else(|| "There's no agents folder.".to_owned())?;
    let bytes = read_in(&dir, &format!("{name}.md"))?;
    String::from_utf8(bytes).map_err(|_| "it isn't UTF-8 text".to_owned())
}

/// Whether the store has a file or link at `<name>.md`.
#[must_use]
pub fn exists(knowledge: &Path, name: &Slug) -> bool {
    fs::symlink_metadata(knowledge.join(rel(name))).is_ok()
}

// ---------------------------------------------------------------- outside Mixtape

/// How a definition in an agent's own folder stands against the store.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum State {
    /// Mixtape has none of that name.
    New,
    /// Mixtape has it byte for byte; mxtp puts Mixtape's link in its place.
    Same,
    /// Mixtape has one of that name with other text.
    Differs,
    /// It can't come in as it is; the sentence says why.
    Blocked(String),
}

/// A definition in an agent's own subagent folder that isn't Mixtape's link.
#[derive(Clone, Debug)]
pub struct OutsideAgent {
    /// `subagent:~/.claude/agents/<file>` (or `~/.codex/agents/<file>`): the id in requests
    /// and in `[keep]`.
    pub key: String,
    pub name: String,
    /// The file as `~/...`.
    pub shown: String,
    /// The home directory anchor under which `path` lives, for ancestor symlink checks.
    pub home: PathBuf,
    pub path: PathBuf,
    pub kind: HarnessKind,
    /// Native format of the harness folder (`Claude`, `OpenCode`, or `Codex`).
    pub format: Format,
    /// Secret-free one-line description from frontmatter or Codex TOML, when valid.
    pub description: String,
    /// True when the file holds a secret-shaped line (never emitted in summaries).
    pub has_secret: bool,
    pub state: State,
    /// The owner chose to leave it outside.
    pub kept: bool,
}

const SECRET_BLOCKED: &str =
    "Holds what looks like a secret; secrets never go in git. Remove the secret first";

/// Reads a regular file in the home, never through a symlink, within [`MAX_BYTES`].
fn read_home_file(home: &Path, path: &Path) -> Result<Vec<u8>, String> {
    match crate::safe_path::check_no_symlinks_along(home, path, false) {
        Ok(true) => {}
        Ok(false) => return Err("it is gone".to_owned()),
        Err(e) => {
            if e.to_string().contains("symlink") {
                return Err("it is a link, so Mixtape doesn't read it".to_owned());
            }
            return Err("it isn't a regular file".to_owned());
        }
    }
    crate::safe_path::read_bounded_regular(path, MAX_BYTES).map_err(|e| {
        if e.kind() == std::io::ErrorKind::FileTooLarge {
            format!("it is over {} KB", MAX_BYTES / 1024)
        } else if e.kind() == std::io::ErrorKind::NotFound {
            "it is gone".to_owned()
        } else if e.to_string().contains("symlink") {
            "it is a link, so Mixtape doesn't read it".to_owned()
        } else {
            e.to_string()
        }
    })
}

fn format_ext(format: Format) -> &'static str {
    match format {
        Format::Codex => "toml",
        Format::Claude | Format::OpenCode => "md",
    }
}

/// Converts raw bytes from `format` into canonical store markdown and validates with [`check`],
/// refusing secrets without repeating them.
fn parse_outside_bytes(
    format: Format,
    name: &str,
    bytes: &[u8],
) -> Result<(String, Header), (String, bool)> {
    let raw = std::str::from_utf8(bytes).map_err(|_| {
        (
            "It isn't UTF-8 text, so Mixtape can't show or edit it.".to_owned(),
            false,
        )
    })?;
    if raw.contains('\0') {
        return Err((
            "The text holds a NUL character; subagents are plain text.".to_owned(),
            false,
        ));
    }
    if secret_line(raw).is_some() {
        return Err((SECRET_BLOCKED.to_owned(), true));
    }
    let store_text = match format {
        Format::Claude => raw.to_owned(),
        Format::OpenCode | Format::Codex => commands::to_store(DefKind::Agent, format, name, raw)
            .map_err(|e| (capitalize_sentence(&e), false))?,
    };
    if secret_line(&store_text).is_some() {
        return Err((SECRET_BLOCKED.to_owned(), true));
    }
    let header = check(name, &store_text).map_err(|e| (e, false))?;
    Ok((store_text, header))
}

fn capitalize_sentence(s: &str) -> String {
    let mut chars = s.chars();
    match chars.next() {
        None => String::new(),
        Some(first) => first.to_uppercase().collect::<String>() + chars.as_str(),
    }
}

/// The regular subagent files in every subagent-capable harness folder (`*.md` for Claude
/// Code, `OpenCode`, and Grok Build; `*.toml` for Codex; symlinks are skipped), each compared
/// with the store.
#[must_use]
pub fn outside(home: &Path, knowledge: &Path, keep: &Keep) -> Vec<OutsideAgent> {
    outside_for_machine(home, knowledge, keep, None)
}

/// Like [`outside`], scoped to a specific remote `machine` when `Some`: remote machines
/// suppress only on machine-qualified `[keep]` entries (`subagent:<machine>:<shown>`) so
/// hub-local "Leave it outside" (`subagent:<shown>`) never cross-hides another machine's
/// subagent. When `machine` is `None` (hub-local scan), unqualified hub-local `[keep]`
/// entries apply.
#[must_use]
pub fn outside_for_machine(
    home: &Path,
    knowledge: &Path,
    keep: &Keep,
    machine: Option<&str>,
) -> Vec<OutsideAgent> {
    let mut out = Vec::new();
    let mut seen_dirs = BTreeSet::new();
    for layout in mixtape_harness::layouts() {
        for &dir_rel in layout.agent_dirs {
            if !seen_dirs.insert(dir_rel) {
                continue;
            }
            let Some(format) = commands::agent_format(dir_rel) else {
                continue;
            };
            let ext = format_ext(format);
            let suffix = format!(".{ext}");
            let dir = home.join(dir_rel);
            if !crate::safe_path::check_no_symlinks_along(home, &dir, true).is_ok_and(|ok| ok) {
                continue;
            }
            let mut files: Vec<(String, PathBuf)> = fs::read_dir(&dir)
                .into_iter()
                .flatten()
                .flatten()
                .take(MAX_ENTRIES)
                .filter_map(|e| Some((e.file_name().into_string().ok()?, e.path())))
                .filter(|(n, p)| {
                    !n.starts_with('.')
                        && n.strip_suffix(&suffix).is_some_and(|s| !s.is_empty())
                        && fs::symlink_metadata(p)
                            .is_ok_and(|m| !m.file_type().is_symlink() && m.is_file())
                })
                .collect();
            files.sort();
            for (file, path) in files {
                let name = file.strip_suffix(&suffix).unwrap_or(&file).to_owned();
                let shown = format!("~/{dir_rel}/{file}");
                let (state, description, has_secret) =
                    inspect_outside(home, knowledge, format, &name, &path);
                let kept = match machine {
                    Some(m) => keep.keeps_remote(KeepKind::Subagent, m, &shown),
                    None => {
                        keep.keeps(KeepKind::Subagent, &shown)
                            || keep.keeps(KeepKind::Agent, &shown)
                    }
                };
                out.push(OutsideAgent {
                    key: Keep::key(KeepKind::Subagent, &shown),
                    kept,
                    name,
                    shown,
                    home: home.to_path_buf(),
                    path,
                    kind: layout.kind,
                    format,
                    description,
                    has_secret,
                    state,
                });
            }
        }
    }
    out
}

fn inspect_outside(
    home: &Path,
    knowledge: &Path,
    format: Format,
    name: &str,
    path: &Path,
) -> (State, String, bool) {
    let Ok(slug) = Slug::new(name) else {
        return (
            State::Blocked("Its name isn't lowercase-with-hyphens; rename it first".to_owned()),
            String::new(),
            false,
        );
    };
    let bytes = match read_home_file(home, path) {
        Ok(b) => b,
        Err(why) => return (State::Blocked(why), String::new(), false),
    };
    let (theirs, header) = match parse_outside_bytes(format, name, &bytes) {
        Ok(parsed) => parsed,
        Err((why, has_secret)) => return (State::Blocked(why), String::new(), has_secret),
    };
    if !exists(knowledge, &slug) {
        return (State::New, header.description, false);
    }
    let state = match read(knowledge, &slug) {
        Ok(ours) if ours == theirs => State::Same,
        Ok(ours) if format != Format::Claude => {
            let matches_rendered = commands::parse(&ours).is_ok_and(|def| {
                matches!(
                    commands::render(DefKind::Agent, format, name, &def),
                    Rendered::File(rendered) if rendered == bytes
                )
            });
            if matches_rendered {
                State::Same
            } else {
                State::Differs
            }
        }
        _ => State::Differs,
    };
    (state, header.description, false)
}

/// An outside definition's canonical store markdown text, read again through symlink-refusing
/// bounded helpers and checked, for bringing it in.
///
/// # Errors
/// It is gone, is a symlink, exceeds [`MAX_BYTES`], holds a secret, or doesn't pass [`check`].
pub fn outside_text(item: &OutsideAgent) -> Result<String, String> {
    let bytes =
        read_home_file(&item.home, &item.path).map_err(|why| format!("{}: {why}.", item.shown))?;
    parse_outside_bytes(item.format, &item.name, &bytes)
        .map(|(text, _)| text)
        .map_err(|(why, _)| format!("{}: {why}", item.shown))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_definition_needs_a_matching_name_and_a_description() {
        let ok =
            "---\nname: rev\ndescription: Reviews\ntools: [Read, Grep]\nmodel: opus\n---\nGo.\n";
        let h = check("rev", ok).unwrap();
        assert_eq!(h.description, "Reviews");
        assert_eq!(
            h.fields,
            vec![
                ("tools".to_owned(), "Read, Grep".to_owned()),
                ("model".to_owned(), "opus".to_owned())
            ]
        );
        for (text, says) in [
            ("no frontmatter\n", "Start it with a frontmatter block"),
            ("---\nname: rev\n", "Start it with a frontmatter block"),
            ("---\nname: [rev\n---\n", "isn't valid YAML"),
            ("---\n- a\n---\n", "must be a list of keys"),
            (
                "---\nname: other\ndescription: d\n---\n",
                "frontmatter name (other) must match its file name (rev.md)",
            ),
            ("---\ndescription: d\n---\n", "Add name: rev"),
            ("---\nname: rev\n---\n", "Add a description"),
            ("---\nname: rev\ndescription: d\n---\n\0", "NUL"),
        ] {
            let e = check("rev", text).unwrap_err();
            assert!(e.contains(says), "{text:?}: {e}");
        }
        assert!(check("Rev", ok).unwrap_err().contains("lowercase"));
        let big = format!(
            "---\nname: rev\ndescription: d\n---\n{}",
            "x".repeat(300_000)
        );
        assert!(check("rev", &big).unwrap_err().contains("at most 256 KB"));
        assert!(
            check_bytes("rev", &[0xff, 0xfe])
                .unwrap_err()
                .contains("UTF-8")
        );
    }

    #[test]
    fn a_new_definition_reads_back() {
        let t = template("helper", "Helps: with \"quotes\"");
        assert_eq!(
            check("helper", &t).unwrap().description,
            "Helps: with \"quotes\""
        );
    }

    #[test]
    fn the_store_lists_problems_and_never_follows_a_link() {
        let tmp = tempfile::tempdir().unwrap();
        let k = tmp.path();
        fs::create_dir_all(k.join("agents")).unwrap();
        fs::write(
            k.join("agents/good.md"),
            "---\nname: good\ndescription: g\n---\nBody\n",
        )
        .unwrap();
        fs::write(k.join("agents/bad.md"), "no header\n").unwrap();
        fs::write(k.join("secret.md"), "---\nname: spy\ndescription: s\n---\n").unwrap();
        std::os::unix::fs::symlink("../secret.md", k.join("agents/spy.md")).unwrap();
        let got = list(k);
        let by = |n: &str| got.iter().find(|s| s.name == n).unwrap();
        assert_eq!(by("good").body, "Body\n");
        assert!(by("good").problem.is_none());
        assert!(
            by("bad")
                .problem
                .as_deref()
                .unwrap()
                .contains("frontmatter")
        );
        assert!(by("spy").problem.as_deref().unwrap().contains("link"));
        assert!(read(k, &Slug::new("spy").unwrap()).is_err());
    }

    #[test]
    fn outside_files_compare_with_the_store() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let k = home.join("Knowledge");
        let agents = home.join(".claude/agents");
        fs::create_dir_all(k.join("agents")).unwrap();
        fs::create_dir_all(&agents).unwrap();
        let def = |n: &str, body: &str| format!("---\nname: {n}\ndescription: d\n---\n{body}\n");
        fs::write(k.join("agents/same.md"), def("same", "x")).unwrap();
        fs::write(k.join("agents/diff.md"), def("diff", "ours")).unwrap();
        fs::write(agents.join("same.md"), def("same", "x")).unwrap();
        fs::write(agents.join("diff.md"), def("diff", "theirs")).unwrap();
        fs::write(agents.join("new.md"), def("new", "y")).unwrap();
        fs::write(agents.join("Bad Name.md"), def("x", "y")).unwrap();
        fs::write(agents.join("notes.txt"), "not a definition").unwrap();
        std::os::unix::fs::symlink(k.join("agents/same.md"), agents.join("linked.md")).unwrap();
        let mut keep = Keep::default();
        keep.items
            .insert(Keep::key(KeepKind::Subagent, "~/.claude/agents/new.md"));
        let got = outside(home, &k, &keep);
        let states: Vec<(&str, &State, bool)> = got
            .iter()
            .map(|o| (o.name.as_str(), &o.state, o.kept))
            .collect();
        assert_eq!(states.len(), 4, "{states:?}");
        assert!(matches!(states[0], ("Bad Name", State::Blocked(_), false)));
        assert_eq!(states[1], ("diff", &State::Differs, false));
        assert_eq!(states[2], ("new", &State::New, true));
        assert_eq!(states[3], ("same", &State::Same, false));
        assert_eq!(got[2].key, "subagent:~/.claude/agents/new.md");
    }

    #[test]
    #[allow(clippy::too_many_lines)]
    fn outside_discovers_codex_toml_opencode_and_grok_and_refuses_symlinks_and_secrets() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let k = home.join("Knowledge");
        fs::create_dir_all(k.join("agents")).unwrap();

        // Codex TOML subagents (new, same, non-portable key blocked, secret blocked)
        let codex = home.join(".codex/agents");
        fs::create_dir_all(&codex).unwrap();
        let store_same = "---\nname: synced\ndescription: \"Synced agent\"\n---\nDo the thing.\n";
        fs::write(k.join("agents/synced.md"), store_same).unwrap();
        fs::write(
            codex.join("synced.toml"),
            "name = \"synced\"\ndescription = \"Synced agent\"\ndeveloper_instructions = \"Do the thing.\"\n",
        )
        .unwrap();
        fs::write(
            codex.join("codex-helper.toml"),
            "name = \"codex-helper\"\ndescription = \"Reviews Rust\"\ndeveloper_instructions = \"Check lifetimes.\"\n",
        )
        .unwrap();
        fs::write(
            codex.join("extra-key.toml"),
            "name = \"extra-key\"\ndescription = \"Extra\"\ndeveloper_instructions = \"Go\"\nmodel = \"o3\"\n",
        )
        .unwrap();
        let fake = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");
        fs::write(
            codex.join("leaky.toml"),
            format!(
                "name = \"leaky\"\ndescription = \"Uses {fake}\"\ndeveloper_instructions = \"Use {fake}\"\n"
            ),
        )
        .unwrap();
        // Markdown file inside Codex folder is ignored (Codex uses .toml).
        fs::write(
            codex.join("ignored.md"),
            "---\nname: ignored\ndescription: d\n---\n",
        )
        .unwrap();

        // OpenCode subagent (portable vs main agent blocked)
        let opencode = home.join(".config/opencode/agents");
        fs::create_dir_all(&opencode).unwrap();
        fs::write(
            opencode.join("oc-plan.md"),
            "---\ndescription: \"Plans in OpenCode\"\nmode: subagent\n---\nPlan carefully.\n",
        )
        .unwrap();
        fs::write(
            opencode.join("oc-main.md"),
            "---\ndescription: \"Main\"\nmode: primary\n---\nPrimary.\n",
        )
        .unwrap();

        // Grok Build subagent + symlinked dir check
        let grok = home.join(".grok/agents");
        fs::create_dir_all(&grok).unwrap();
        fs::write(
            grok.join("grok-rev.md"),
            "---\nname: grok-rev\ndescription: Grok reviewer\n---\nReview.\n",
        )
        .unwrap();

        // Symlinked agent directory (.claude/agents -> outside) is completely refused.
        let outside_dir = home.join("sneaky");
        fs::create_dir_all(&outside_dir).unwrap();
        fs::write(
            outside_dir.join("escaped.md"),
            "---\nname: escaped\ndescription: Nope\n---\nHi\n",
        )
        .unwrap();
        fs::create_dir_all(home.join(".claude")).unwrap();
        std::os::unix::fs::symlink(&outside_dir, home.join(".claude/agents")).unwrap();

        let mut keep = Keep::default();
        keep.items.insert(Keep::remote_key(
            KeepKind::Subagent,
            "laptop",
            "~/.grok/agents/grok-rev.md",
        ));

        let got = outside_for_machine(home, &k, &keep, Some("laptop"));
        let by = |n: &str| got.iter().find(|o| o.name == n).unwrap();

        // Symlinked directory was skipped completely.
        assert!(got.iter().all(|o| o.name != "escaped"));
        assert!(got.iter().all(|o| o.name != "ignored"));

        // Codex .toml items
        let helper = by("codex-helper");
        assert_eq!(helper.kind, HarnessKind::Codex);
        assert_eq!(helper.format, Format::Codex);
        assert_eq!(helper.state, State::New);
        assert_eq!(helper.description, "Reviews Rust");
        assert!(!helper.has_secret);
        let converted = outside_text(helper).unwrap();
        assert!(converted.contains("name: codex-helper"), "{converted}");
        assert!(converted.contains("Check lifetimes."), "{converted}");

        assert_eq!(by("synced").state, State::Same);
        assert!(matches!(by("extra-key").state, State::Blocked(_)));

        let leaky = by("leaky");
        assert!(leaky.has_secret);
        assert_eq!(leaky.description, "");
        assert!(matches!(&leaky.state, State::Blocked(m) if m.contains("secret")));
        assert!(!format!("{leaky:?}").contains(&fake));
        let err = outside_text(leaky).unwrap_err();
        assert!(!err.contains(&fake));

        // OpenCode items
        let oc = by("oc-plan");
        assert_eq!(oc.kind, HarnessKind::OpenCode);
        assert_eq!(oc.format, Format::OpenCode);
        assert_eq!(oc.state, State::New);
        assert_eq!(oc.description, "Plans in OpenCode");
        let oc_converted = outside_text(oc).unwrap();
        assert!(oc_converted.contains("name: oc-plan"), "{oc_converted}");
        assert!(matches!(by("oc-main").state, State::Blocked(_)));

        // Machine-qualified keep honored for laptop, not for workstation.
        assert!(by("grok-rev").kept);
        let other = outside_for_machine(home, &k, &keep, Some("workstation"));
        assert!(!other.iter().find(|o| o.name == "grok-rev").unwrap().kept);

        // Unqualified hub-local keep hides only hub-local `outside`, NEVER remote `outside_for_machine`.
        let mut hub_only_keep = Keep::default();
        hub_only_keep
            .items
            .insert(Keep::key(KeepKind::Subagent, "~/.grok/agents/grok-rev.md"));
        let hub_scan = outside(home, &k, &hub_only_keep);
        assert!(hub_scan.iter().find(|o| o.name == "grok-rev").unwrap().kept);
        let remote_scan = outside_for_machine(home, &k, &hub_only_keep, Some("laptop"));
        assert!(
            !remote_scan
                .iter()
                .find(|o| o.name == "grok-rev")
                .unwrap()
                .kept
        );
    }

    #[test]
    fn outside_text_refuses_symlinked_ancestor_directory() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let k = home.join("Knowledge");
        fs::create_dir_all(&k).unwrap();
        let agents_dir = home.join(".claude/agents");
        fs::create_dir_all(&agents_dir).unwrap();
        let valid = "---\nname: helper\ndescription: Helps\n---\nHelp.\n";
        fs::write(agents_dir.join("helper.md"), valid).unwrap();

        let scanned = outside(home, &k, &Keep::default());
        let item = scanned.iter().find(|o| o.name == "helper").unwrap().clone();
        assert!(outside_text(&item).is_ok());

        // Replace ancestor directory `.claude/agents` with a symlink after scanning (TOCTOU).
        let target_dir = home.join("redirected");
        fs::create_dir_all(&target_dir).unwrap();
        fs::write(target_dir.join("helper.md"), valid).unwrap();
        fs::remove_dir_all(&agents_dir).unwrap();
        std::os::unix::fs::symlink(&target_dir, &agents_dir).unwrap();

        let err = outside_text(&item).unwrap_err();
        assert!(err.contains("link"), "{err}");
    }
}
