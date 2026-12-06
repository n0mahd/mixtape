//! What the CLI commands touch outside themselves: the hub's CLI API, files, stdin and
//! the terminal. [`Live`] is the real one; tests drive the commands with a stand-in.

use std::io::{IsTerminal as _, Read as _, Write as _};
use std::path::Path;

use serde_json::Value;

/// At most this many files go up with one skill (the hub refuses more).
const MAX_SKILL_FILES: usize = 50;
/// A file bigger than this isn't sent (the hub's limit for one text file).
const MAX_FILE_BYTES: u64 = 256 * 1024;

pub trait Io {
    /// One call to the hub's CLI API.
    ///
    /// # Errors
    /// The hub refused it or couldn't be reached.
    fn call(&mut self, method: &str, path: &str, body: Option<&Value>) -> Result<Value, String>;
    /// A text file's content, or stdin's for `-`.
    ///
    /// # Errors
    /// It can't be read or isn't UTF-8.
    fn read_text(&mut self, path: &str) -> Result<String, String>;
    /// A skill folder's `SKILL.md` and its other text files (relative path, content).
    ///
    /// # Errors
    /// It holds no `SKILL.md` or can't be read.
    fn read_skill(&mut self, path: &str) -> Result<(String, Vec<(String, String)>), String>;
    /// Whether `path` is a file or folder here.
    fn exists(&self, path: &str) -> bool;
    /// A secret: stdin when it isn't a terminal, else a prompt that doesn't echo.
    ///
    /// # Errors
    /// Nothing could be read.
    fn read_secret(&mut self, prompt: &str) -> Result<String, String>;
    /// One call to the hub with raw bytes either way (a blob, a `.zip`): the answer, at
    /// most `limit` bytes of it.
    ///
    /// # Errors
    /// The hub refused it, couldn't be reached or answered more than `limit`.
    fn bytes(
        &mut self,
        method: &str,
        path: &str,
        body: Option<(&str, Vec<u8>)>,
        limit: u64,
    ) -> Result<Vec<u8>, String> {
        let _ = (body, limit);
        Err(format!("can't send {method} {path} here"))
    }
    /// The hub's address, for links.
    fn hub(&self) -> String {
        String::new()
    }
    /// A line for the owner (stdout).
    fn say(&mut self, line: &str);
    /// A note for the owner (stderr).
    fn note(&mut self, line: &str);
}

/// The real hub, files and terminal.
pub struct Live {
    pub hub: String,
    pub token: String,
}

impl std::fmt::Debug for Live {
    /// The token stays out of any debug output.
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Live")
            .field("hub", &self.hub)
            .finish_non_exhaustive()
    }
}

impl Io for Live {
    fn call(&mut self, method: &str, path: &str, body: Option<&Value>) -> Result<Value, String> {
        crate::http::admin_call(&self.hub, &self.token, method, path, body)
    }

    fn bytes(
        &mut self,
        method: &str,
        path: &str,
        body: Option<(&str, Vec<u8>)>,
        limit: u64,
    ) -> Result<Vec<u8>, String> {
        crate::http::bytes_call(&self.hub, &self.token, (method, path), body, limit)
    }

    fn hub(&self) -> String {
        self.hub.clone()
    }

    fn read_text(&mut self, path: &str) -> Result<String, String> {
        if path == "-" {
            let mut text = String::new();
            std::io::stdin()
                .read_to_string(&mut text)
                .map_err(|e| format!("can't read stdin: {e}"))?;
            return Ok(text);
        }
        std::fs::read_to_string(path).map_err(|e| format!("can't read {path}: {e}"))
    }

    fn read_skill(&mut self, path: &str) -> Result<(String, Vec<(String, String)>), String> {
        read_skill_folder(Path::new(path))
    }

    fn exists(&self, path: &str) -> bool {
        Path::new(path).exists()
    }

    fn read_secret(&mut self, prompt: &str) -> Result<String, String> {
        read_secret(prompt)
    }

    fn say(&mut self, line: &str) {
        println!("{line}");
    }

    fn note(&mut self, line: &str) {
        eprintln!("{line}");
    }
}

/// `SKILL.md` and the other text files of a skill folder (or the folder holding a
/// `SKILL.md` given by itself). Hidden files, links, binary and oversized files stay
/// behind, each said on stderr.
///
/// # Errors
/// No `SKILL.md`, or it can't be read.
pub fn read_skill_folder(path: &Path) -> Result<(String, Vec<(String, String)>), String> {
    let dir = if path.file_name().is_some_and(|n| n == "SKILL.md") {
        path.parent().unwrap_or(path).to_path_buf()
    } else {
        path.to_path_buf()
    };
    let skill_md = std::fs::read_to_string(dir.join("SKILL.md"))
        .map_err(|e| format!("{} has no readable SKILL.md: {e}", dir.display()))?;
    let mut files = Vec::new();
    let mut stack = vec![dir.clone()];
    while let Some(d) = stack.pop() {
        let mut entries: Vec<_> = std::fs::read_dir(&d)
            .map_err(|e| format!("can't read {}: {e}", d.display()))?
            .flatten()
            .collect();
        entries.sort_by_key(std::fs::DirEntry::file_name);
        for entry in entries {
            let p = entry.path();
            let name = entry.file_name().to_string_lossy().into_owned();
            let Ok(rel) = p.strip_prefix(&dir) else {
                continue;
            };
            let rel = rel.to_string_lossy().into_owned();
            if name.starts_with('.') || rel == "SKILL.md" {
                continue;
            }
            let Ok(meta) = std::fs::symlink_metadata(&p) else {
                continue;
            };
            if meta.file_type().is_symlink() {
                eprintln!("note: left out {rel} (a link)");
            } else if meta.is_dir() {
                stack.push(p);
            } else if meta.len() > MAX_FILE_BYTES {
                eprintln!("note: left out {rel} (over 256 KiB)");
            } else {
                match std::fs::read(&p).map(String::from_utf8) {
                    Ok(Ok(text)) => files.push((rel, text)),
                    _ => eprintln!("note: left out {rel} (not text)"),
                }
            }
        }
    }
    if files.len() > MAX_SKILL_FILES {
        return Err(format!(
            "{} holds {} files besides SKILL.md; the hub takes at most {MAX_SKILL_FILES} at once",
            dir.display(),
            files.len()
        ));
    }
    Ok((skill_md, files))
}

/// A secret from stdin (piped) or a terminal prompt with echo off. Never an argument, so
/// it stays out of shell history and the process list.
fn read_secret(prompt: &str) -> Result<String, String> {
    if !std::io::stdin().is_terminal() {
        let mut text = String::new();
        std::io::stdin()
            .read_to_string(&mut text)
            .map_err(|e| format!("can't read stdin: {e}"))?;
        return Ok(text.trim_end_matches(['\n', '\r']).to_owned());
    }
    let tty = || std::fs::File::open("/dev/tty");
    let stty = |arg: &str| {
        tty().ok().and_then(|t| {
            std::process::Command::new("stty")
                .arg(arg)
                .stdin(t)
                .status()
                .ok()
        })
    };
    eprint!("{prompt}");
    let _ = std::io::stderr().flush();
    let hidden = stty("-echo").is_some_and(|s| s.success());
    if !hidden {
        return Err(
            "can't turn the terminal's echo off; pipe the value in instead (`… < file`)".to_owned(),
        );
    }
    let mut line = String::new();
    let read = std::io::stdin().read_line(&mut line);
    stty("echo");
    eprintln!();
    read.map_err(|e| format!("can't read the value: {e}"))?;
    Ok(line.trim_end_matches(['\n', '\r']).to_owned())
}
