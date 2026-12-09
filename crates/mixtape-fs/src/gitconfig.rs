//! A git checkout's config, read straight from its `.git` folder (bounded, no git process,
//! nothing run from the repo's config). Shared by mxtp's project finder and the MCP
//! check of which repo a path lives in.

use std::collections::BTreeMap;
use std::fs;
use std::io::Read as _;
use std::path::{Path, PathBuf};

/// A config file larger than this isn't read.
pub const MAX_CONFIG: u64 = 64 * 1024;

fn read_small(path: &Path, max: u64) -> Option<Vec<u8>> {
    let meta = fs::metadata(path).ok()?;
    if !meta.is_file() || meta.len() > max {
        return None;
    }
    let mut bytes = Vec::new();
    fs::File::open(path)
        .ok()?
        .take(max)
        .read_to_end(&mut bytes)
        .ok()?;
    Some(bytes)
}

/// The values of a git config file, keyed `section.key` or `section.subsection.key`
/// (section and key in lower case). Enough for `remote.<name>.url` and
/// `extensions.objectformat`; includes and conditional includes aren't followed.
#[must_use]
pub fn parse_config(text: &str) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    let mut section = String::new();
    for raw in text.lines() {
        let line = raw.trim();
        if line.starts_with('[') {
            let Some(end) = line.find(']') else { continue };
            let inner = &line[1..end];
            section = match inner.split_once(char::is_whitespace) {
                Some((name, sub)) => {
                    let sub = sub.trim().trim_matches('"');
                    format!("{}.{sub}", name.to_ascii_lowercase())
                }
                None => inner.to_ascii_lowercase(),
            };
            continue;
        }
        if line.is_empty() || line.starts_with(['#', ';']) || section.is_empty() {
            continue;
        }
        let (key, value) = line.split_once('=').unwrap_or((line, "true"));
        // A comment starts at `#` or `;` outside quotes; quotes themselves go.
        let mut clean = String::new();
        let mut quoted = false;
        for c in value.trim().chars() {
            match c {
                '"' => quoted = !quoted,
                '#' | ';' if !quoted => break,
                c => clean.push(c),
            }
        }
        let value = clean.trim();
        out.insert(
            format!("{section}.{}", key.trim().to_ascii_lowercase()),
            value.to_owned(),
        );
    }
    out
}

/// The git folder whose `config` holds `dir`'s remotes, when `dir` is the top of a
/// checkout: its `.git` folder, or for a worktree (`.git` is a file naming the git folder)
/// the main repo's folder (`commondir`).
fn git_dir(dir: &Path) -> Option<PathBuf> {
    let git = dir.join(".git");
    let meta = fs::metadata(&git).ok()?;
    if meta.is_dir() {
        return Some(git);
    }
    let text = String::from_utf8(read_small(&git, 4096)?).ok()?;
    let at = PathBuf::from(text.trim().strip_prefix("gitdir:")?.trim());
    let at = if at.is_absolute() { at } else { dir.join(at) };
    match read_small(&at.join("commondir"), 4096) {
        Some(c) => {
            let common = PathBuf::from(String::from_utf8_lossy(&c).trim());
            Some(if common.is_absolute() {
                common
            } else {
                at.join(common)
            })
        }
        None => Some(at),
    }
}

/// Every remote URL of the checkout whose top is `dir` (worktrees included), or nothing
/// when `dir` isn't the top of one.
#[must_use]
pub fn remotes(dir: &Path) -> Vec<String> {
    let Some(git) = git_dir(dir) else {
        return Vec::new();
    };
    let Some(bytes) = read_small(&git.join("config"), MAX_CONFIG) else {
        return Vec::new();
    };
    parse_config(&String::from_utf8_lossy(&bytes))
        .into_iter()
        .filter(|(k, _)| k.starts_with("remote.") && k.rsplit('.').next() == Some("url"))
        .map(|(_, v)| v)
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn config_values_are_read_like_git_reads_them() {
        let c = parse_config(
            "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = \"git@h:o/r.git\" # mine\n\
             \tfetch = +refs/heads/*:refs/remotes/origin/*\n[Extensions]\n\tobjectFormat = sha256\n",
        );
        assert_eq!(c["remote.origin.url"], "git@h:o/r.git");
        assert_eq!(c["extensions.objectformat"], "sha256");
        assert_eq!(c["core.bare"], "false");
    }

    #[test]
    fn a_worktree_reads_the_main_repos_remotes() {
        let t = tempfile::tempdir().unwrap();
        let main = t.path().join("main");
        fs::create_dir_all(main.join(".git/worktrees/wt")).unwrap();
        fs::write(
            main.join(".git/config"),
            "[remote \"origin\"]\n\turl = git@h:me/knowledge.git\n",
        )
        .unwrap();
        fs::write(main.join(".git/worktrees/wt/commondir"), "../..\n").unwrap();
        let wt = t.path().join("wt");
        fs::create_dir_all(&wt).unwrap();
        fs::write(
            wt.join(".git"),
            format!("gitdir: {}\n", main.join(".git/worktrees/wt").display()),
        )
        .unwrap();
        assert_eq!(remotes(&main), ["git@h:me/knowledge.git"]);
        assert_eq!(remotes(&wt), ["git@h:me/knowledge.git"]);
        assert_eq!(remotes(t.path()), Vec::<String>::new());
    }
}
