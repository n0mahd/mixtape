//! Subagent definitions: `<knowledge>/agents/<name>.md` in the store (decision 0028) and
//! the ones in agents' own folders that aren't in Mixtape yet (`~/.claude/agents/*.md`).
//!
//! A definition is one markdown file with a YAML frontmatter block holding at least `name`
//! (the file's name without `.md`) and `description`, then the prompt. The format is
//! Claude Code's (`crates/mixtape-harness/HARNESSES.md`); the folder each agent reads comes
//! from its layout's `agent_dirs`, so another harness's subagents join by adding its folder
//! there once its format is checked. Nothing here follows a link: mixtaped skips a linked
//! definition (`library::installable_file`), so the store never gains one.

use std::fs;
use std::io::Read as _;
use std::path::{Path, PathBuf};

use cap_std::ambient_authority;
use cap_std::fs::Dir;
use mixtape_core::catalog::{Keep, KeepKind, split_frontmatter};
use mixtape_core::kernel::{HarnessKind, Slug};

/// The store folder, inside the knowledge repo.
pub const DIR: &str = "agents";
/// The biggest definition Mixtape reads, saves or brings in.
pub const MAX_BYTES: u64 = 256 * 1024;
/// Definitions listed from any one folder.
const MAX_ENTRIES: usize = 500;

/// `<name>.md`, exactly as mixtaped counts a definition (lowercase extension).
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
    /// Mixtape has it byte for byte; mixtaped puts Mixtape's link in its place.
    Same,
    /// Mixtape has one of that name with other text.
    Differs,
    /// It can't come in as it is; the sentence says why.
    Blocked(String),
}

/// A definition in an agent's own subagent folder that isn't Mixtape's link.
#[derive(Clone, Debug)]
pub struct OutsideAgent {
    /// `subagent:~/.claude/agents/<file>`: the id in requests and in `[keep]`.
    pub key: String,
    pub name: String,
    /// The file as `~/...`.
    pub shown: String,
    pub path: PathBuf,
    pub kind: HarnessKind,
    pub state: State,
    /// The owner chose to leave it outside.
    pub kept: bool,
}

/// Reads a regular file in the home, never through a link, within [`MAX_BYTES`].
fn read_home_file(path: &Path) -> Result<Vec<u8>, String> {
    let meta = fs::symlink_metadata(path).map_err(|_| "it is gone".to_owned())?;
    if !meta.is_file() {
        return Err("it isn't a regular file".to_owned());
    }
    if meta.len() > MAX_BYTES {
        return Err(format!("it is over {} KB", MAX_BYTES / 1024));
    }
    let mut bytes = Vec::new();
    fs::File::open(path)
        .and_then(|f| f.take(MAX_BYTES + 1).read_to_end(&mut bytes))
        .map_err(|e| e.to_string())?;
    Ok(bytes)
}

/// The regular `*.md` files in each present agent's subagent folder (links are Mixtape's or
/// left alone by mixtaped, so they aren't listed), each compared with the store.
#[must_use]
pub fn outside(home: &Path, knowledge: &Path, keep: &Keep) -> Vec<OutsideAgent> {
    let mut out = Vec::new();
    for layout in mixtape_harness::layouts() {
        let Some(&dir_rel) = layout.agent_dirs.first() else {
            continue;
        };
        let dir = home.join(dir_rel);
        if !fs::symlink_metadata(&dir).is_ok_and(|m| m.is_dir()) {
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
                    && is_md(n)
                    && fs::symlink_metadata(p).is_ok_and(|m| m.is_file())
            })
            .collect();
        files.sort();
        for (file, path) in files {
            let name = file.trim_end_matches(".md").to_owned();
            let shown = format!("~/{dir_rel}/{file}");
            let state = outside_state(knowledge, &name, &path);
            out.push(OutsideAgent {
                key: Keep::key(KeepKind::Subagent, &shown),
                kept: keep.keeps(KeepKind::Subagent, &shown),
                name,
                shown,
                path,
                kind: layout.kind,
                state,
            });
        }
    }
    out
}

fn outside_state(knowledge: &Path, name: &str, path: &Path) -> State {
    let Ok(slug) = Slug::new(name) else {
        return State::Blocked("Its name isn't lowercase-with-hyphens; rename it first".to_owned());
    };
    let theirs = match read_home_file(path).and_then(|b| check_bytes(name, &b)) {
        Ok((text, _)) => text,
        Err(why) => return State::Blocked(why),
    };
    if !exists(knowledge, &slug) {
        return State::New;
    }
    match read(knowledge, &slug) {
        Ok(ours) if ours == theirs => State::Same,
        _ => State::Differs,
    }
}

/// An outside definition's text, read again and checked, for bringing it in.
///
/// # Errors
/// It is gone, isn't a regular file, or doesn't pass [`check`].
pub fn outside_text(item: &OutsideAgent) -> Result<String, String> {
    let bytes = read_home_file(&item.path).map_err(|why| format!("{}: {why}.", item.shown))?;
    check_bytes(&item.name, &bytes)
        .map(|(text, _)| text)
        .map_err(|why| format!("{}: {why}", item.shown))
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
}
