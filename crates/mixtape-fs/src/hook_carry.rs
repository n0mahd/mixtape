//! Carrying the file a hook's command runs into the hook's folder in Mixtape (decision "A
//! hook brought into Mixtape carries its script"). Used by Bring in and by the one-time
//! repair of hooks brought in before, so both check the file the same way.

use std::io::Read as _;
use std::path::{Path, PathBuf};

use mixtape_core::catalog::hook_command::{self, PathAt, plain_file_name};

use crate::library::TreeFile;

/// The largest script Mixtape copies into a hook's folder.
pub const SCRIPT_MAX: u64 = 256 * 1024;

/// What a hook's folder gets from its command.
#[derive(Clone, Debug)]
pub struct Carry {
    /// The command `run.sh` runs: the original, or with its script pointed at the copy.
    pub command: String,
    /// The copy of the script, to sit beside `run.sh`.
    pub file: Option<TreeFile>,
    /// Why the hook can run on this machine only, in a few words; None when it can run
    /// anywhere.
    pub machine_only: Option<String>,
    /// Other local paths the command names, as shown (`~/x`).
    pub also: Vec<String>,
    /// The script it runs from outside its folder, as shown, carried or not.
    pub script: Option<String>,
}

/// Reads `command` and, when it runs a file in the home folder that Mixtape can copy, copies
/// it and points the command at the copy. Anything it can't carry makes the hook this
/// machine's only, never a guess.
#[must_use]
pub fn carry(home: &Path, command: &str) -> Carry {
    let read = hook_command::read(command);
    let mut out = Carry {
        command: command.to_owned(),
        file: None,
        machine_only: None,
        also: read.also.clone(),
        script: read.scripts_outside().next().map(|s| s.path.shown()),
    };
    if let Some(why) = &read.unclear {
        out.machine_only = Some(format!("its command can't be read for sure: {why}"));
        return out;
    }
    if let Some(script) = read.script().filter(|s| !matches!(s.path, PathAt::Own(_))) {
        match read_script(home, &script.path) {
            Ok(file) => {
                let name = file.rel.to_string_lossy().into_owned();
                let Some(c) = read.rewrite(command, &name) else {
                    out.machine_only = Some("its command can't be rewritten".to_owned());
                    return out;
                };
                out.command = c;
                out.file = Some(file);
            }
            Err(why) => {
                out.machine_only = Some(why);
                return out;
            }
        }
    }
    if !read.also.is_empty() {
        out.machine_only = Some(format!("it also names {}", read.also.join(", ")));
    }
    out
}

/// Where a path a command names is on this machine.
fn resolve(home: &Path, path: &PathAt) -> Option<PathBuf> {
    match path {
        PathAt::Home(rest) => Some(home.join(rest)),
        PathAt::Absolute(p) => Some(PathBuf::from(p)),
        PathAt::Own(_) => None,
    }
}

/// Copies the script at `path` for a hook's folder: a regular file (not a link, not a
/// folder) inside the home folder and not in a place for keys (`~/.ssh`, `.env`, `*.pem`,
/// ...), text, at most [`SCRIPT_MAX`], holding nothing that looks like a secret, and using
/// no file beside it; its execute bit kept. The copy is named after the file
/// ([`copy_name`]).
///
/// # Errors
/// Why it can't be copied, in a few words naming the path.
pub fn read_script(home: &Path, path: &PathAt) -> Result<TreeFile, String> {
    let shown = path.shown();
    let at = resolve(home, path).ok_or_else(|| format!("{shown} is already in its folder"))?;
    if key_place(&at) {
        return Err(format!("{shown} is in a place for keys and passwords"));
    }
    let meta =
        std::fs::symlink_metadata(&at).map_err(|_| format!("{shown} is not on this machine"))?;
    if meta.file_type().is_symlink() {
        return Err(format!("{shown} is a link"));
    }
    if meta.is_dir() {
        return Err(format!("{shown} is a folder"));
    }
    if !meta.is_file() {
        return Err(format!("{shown} isn't a plain file"));
    }
    let real_home = std::fs::canonicalize(home).unwrap_or_else(|_| home.to_path_buf());
    let real = std::fs::canonicalize(&at).map_err(|_| format!("{shown} is not on this machine"))?;
    if !real.starts_with(&real_home) {
        return Err(format!("{shown} is outside your home folder"));
    }
    if key_place(&real) {
        return Err(format!("{shown} is in a place for keys and passwords"));
    }
    if meta.len() > SCRIPT_MAX {
        return Err(format!("{shown} is larger than 256 KB"));
    }
    let mut bytes = Vec::new();
    std::fs::File::open(&real)
        .and_then(|f| f.take(SCRIPT_MAX + 1).read_to_end(&mut bytes))
        .map_err(|_| format!("{shown} can't be read"))?;
    if bytes.len() as u64 > SCRIPT_MAX {
        return Err(format!("{shown} is larger than 256 KB"));
    }
    let Ok(text) = std::str::from_utf8(&bytes).map(str::to_owned) else {
        return Err(format!("{shown} isn't text"));
    };
    if text.contains('\0') {
        return Err(format!("{shown} isn't text"));
    }
    // Nothing secret goes in git (the one detector for scripts).
    // Where, never what: the line itself may be the secret.
    if let Some(n) = mixtape_core::catalog::secret::secret_line(&text) {
        return Err(format!(
            "{shown} line {n} looks like a secret; secrets never go in git"
        ));
    }
    if let Some(beside) = sibling_used(&real, &text) {
        return Err(format!(
            "{shown} uses {beside} beside it, which isn't carried"
        ));
    }
    let base = real
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("script");
    Ok(TreeFile {
        rel: PathBuf::from(copy_name(base)),
        bytes,
        executable: executable(&meta),
    })
}

/// Whether a path is somewhere keys and passwords are kept: under `.ssh`, `.gnupg`,
/// `.aws`, `.kube`, `.docker` or `.config/gh`; a `.env*`, `.netrc`, `.git-credentials`,
/// `.pgpass`, `id_rsa`/`id_ed25519`-like, `*.pem` or `*.key` file.
fn key_place(path: &Path) -> bool {
    let parts: Vec<&str> = path
        .components()
        .filter_map(|c| c.as_os_str().to_str())
        .collect();
    let dirs = parts
        .iter()
        .any(|c| matches!(*c, ".ssh" | ".gnupg" | ".aws" | ".kube" | ".docker"))
        || parts.windows(2).any(|w| w == [".config", "gh"]);
    let name = path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or_default()
        .to_ascii_lowercase();
    let ext = Path::new(&name).extension().and_then(|e| e.to_str());
    dirs || name.starts_with(".env")
        || matches!(name.as_str(), ".netrc" | ".git-credentials" | ".pgpass")
        || ["id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"]
            .iter()
            .any(|k| name.starts_with(k))
        || matches!(ext, Some("pem" | "key"))
}

/// Endings of files a script runs or imports by stem (`import guardlib`, `. ./common`).
const CODE: [&str; 14] = [
    "py", "sh", "bash", "zsh", "js", "mjs", "cjs", "ts", "mts", "rb", "pl", "pm", "lua", "php",
];

/// Whether a file beside a script is one it could be using: not a backup or a byproduct
/// (`x.bak`, `x~`, `x.pyc`, `x.log`), and not a project's README, LICENSE and the like.
fn worth_checking(name: &str) -> bool {
    let upper = name.to_ascii_uppercase();
    let generic = [
        "README",
        "LICENSE",
        "LICENCE",
        "CHANGELOG",
        "NOTICE",
        "COPYING",
    ]
    .iter()
    .any(|g| {
        upper == *g
            || [".MD", ".TXT", ".RST"]
                .iter()
                .any(|e| upper == format!("{g}{e}"))
    });
    let byproduct = name.ends_with('~')
        || [".bak", ".pyc", ".log", ".orig", ".swp", ".tmp"]
            .iter()
            .any(|e| name.ends_with(e))
        || name.contains(".bak-")
        || name.contains(".orig-");
    !generic && !byproduct
}

/// The first file beside `script` that its text uses: named in full as a word
/// (`. ./lib.sh`, `open("rules.json")`, `. "$(dirname "$0")/common"`), or, for a code file,
/// by its stem on an import line (`import guardlib`, `from . import guardlib`,
/// `require("./guardlib")`, `importlib.import_module("guardlib")`). Such a script breaks
/// without it, so it isn't carried alone.
fn sibling_used(script: &Path, text: &str) -> Option<String> {
    let dir = script.parent()?;
    let own = script.file_name()?;
    let mut names: Vec<String> = std::fs::read_dir(dir)
        .ok()?
        .flatten()
        .take(1000)
        .filter(|e| e.file_name() != own)
        .filter(|e| e.file_type().is_ok_and(|t| t.is_file() || t.is_symlink()))
        .filter_map(|e| e.file_name().into_string().ok())
        .filter(|n| worth_checking(n))
        .collect();
    names.sort();
    if let Some(file) = names.into_iter().find(|name| names_sibling(text, name)) {
        return Some(file);
    }
    // Folders beside it: `lib/common.sh`, `from utils.llm import x`, `require('./lib')`.
    let mut folders: Vec<String> = std::fs::read_dir(dir)
        .ok()?
        .flatten()
        .take(1000)
        .filter(|e| e.file_type().is_ok_and(|t| t.is_dir()))
        .filter_map(|e| e.file_name().into_string().ok())
        .filter(|n| !n.starts_with('.') && !matches!(n.as_str(), "__pycache__" | "node_modules"))
        .collect();
    folders.sort();
    folders
        .into_iter()
        .find(|f| names_folder(text, f))
        .map(|f| format!("{f}/"))
}

/// Whether `text` uses the folder `name` beside it: as a path part followed by `/`
/// (`"$(dirname "$0")/lib/x"`, `$DIR/lib/x`, `HERE / "utils" / …`), not inside another
/// path (`/usr/lib/`); or as an import's target (`from utils.llm import x`,
/// `import utils`, `require('./lib')`).
fn names_folder(text: &str, name: &str) -> bool {
    let ident = |c: Option<char>| c.is_some_and(|c| c.is_alphanumeric() || matches!(c, '_' | '-'));
    text.lines().any(|line| {
        let t = line.trim_start();
        let importing = t.starts_with("import ")
            || t.starts_with("from ")
            || t.contains("require(")
            || t.contains("import(");
        line.match_indices(name).any(|(i, _)| {
            let before = line[..i].chars().next_back();
            let after = &line[i + name.len()..];
            if ident(before) || ident(after.chars().next()) {
                return false;
            }
            let path_part = after
                .trim_start_matches(['"', '\''])
                .trim_start()
                .starts_with('/');
            // After a `/`, only where the path starts at the script's folder or a variable.
            let rooted = before != Some('/') || {
                let seg_start = line[..i - 1]
                    .rfind(['/', ' ', '"', '\'', '('])
                    .map_or(0, |k| k + 1);
                let seg = &line[seg_start..i - 1];
                seg.ends_with(')') || seg.ends_with('}') || seg == "." || seg.starts_with('$')
            };
            (path_part && rooted)
                || (importing && (after.starts_with('.') || !ident(after.chars().next())))
        })
    })
}

/// Whether `text` uses the file called `name`: as a whole word (a name with no `.` only
/// where the line works with files, and of 3 characters or more), or by stem on an import
/// line when it is a code file.
fn names_sibling(text: &str, name: &str) -> bool {
    let in_full = text.lines().any(|line| {
        if name.contains('.') {
            return whole_word(line, name);
        }
        let files = [
            "/",
            "open(",
            "join(",
            "Path(",
            "source ",
            ". ",
            "exec ",
            "read_text",
            "load(",
        ]
        .iter()
        .any(|m| line.contains(m));
        name.len() >= 3 && files && whole_word(line, name)
    });
    if in_full {
        return true;
    }
    let Some((stem, ext)) = name.rsplit_once('.') else {
        return false;
    };
    if stem.len() < 3 || !CODE.contains(&ext.to_ascii_lowercase().as_str()) {
        return false;
    }
    text.lines().any(|line| {
        let t = line.trim_start();
        let importing = t.starts_with("import ")
            || t.starts_with("from ")
            || t.contains("require(")
            || t.contains("require_relative")
            || t.contains("import_module(")
            || t.contains("__import__(")
            || t.contains("import(")
            || t.starts_with("use ")
            || t.starts_with("source ")
            || t.starts_with(". ");
        importing && whole_word(t, stem)
    })
}

/// Whether `word` appears in `text` with no letter, digit, `_`, `-` or `.` on either side
/// (so `guard.py` isn't found in `guard.py.bak`, nor `lib` in `glib`).
fn whole_word(text: &str, word: &str) -> bool {
    let part = |c: Option<char>| c.is_some_and(|c| c.is_alphanumeric() || matches!(c, '_' | '-'));
    text.match_indices(word).any(|(i, _)| {
        let after = text[i + word.len()..].chars().next();
        let after_dot = after == Some('.')
            && text[i + word.len() + 1..]
                .chars()
                .next()
                .is_some_and(char::is_alphanumeric);
        !part(text[..i].chars().next_back()) && !part(after) && !after_dot
    })
}

#[cfg(unix)]
fn executable(meta: &std::fs::Metadata) -> bool {
    use std::os::unix::fs::PermissionsExt as _;
    meta.permissions().mode() & 0o111 != 0
}

#[cfg(not(unix))]
fn executable(_: &std::fs::Metadata) -> bool {
    false
}

/// The name a copied script gets in a hook's folder: its own name when that is plain and
/// isn't `run.sh` or `hook.toml`, else a plain form of it.
#[must_use]
pub fn copy_name(base: &str) -> String {
    let mut name: String = base
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-') {
                c
            } else {
                '-'
            }
        })
        .collect();
    name = name.trim_start_matches(['.', '-']).to_owned();
    name.truncate(80);
    if name.is_empty() {
        "script".clone_into(&mut name);
    }
    if ["run.sh", "hook.toml"]
        .iter()
        .any(|n| name.eq_ignore_ascii_case(n))
    {
        name = format!("wrapped-{name}");
    }
    debug_assert!(plain_file_name(&name));
    name
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn copy_names_are_plain_and_never_clash() {
        assert_eq!(copy_name("no-worktrees.py"), "no-worktrees.py");
        assert_eq!(copy_name("a b.py"), "a-b.py");
        assert_eq!(copy_name(".hidden.sh"), "hidden.sh");
        assert_eq!(copy_name("run.sh"), "wrapped-run.sh");
        assert_eq!(copy_name("Hook.toml"), "wrapped-Hook.toml");
        assert_eq!(copy_name("..."), "script");
    }

    #[cfg(unix)]
    #[test]
    fn a_script_in_the_home_is_carried_and_others_are_not() {
        use std::os::unix::fs::PermissionsExt as _;
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        std::fs::create_dir_all(home.join(".claude/hooks")).unwrap();
        let script = home.join(".claude/hooks/guard.py");
        std::fs::write(&script, "print('ok')\n").unwrap();
        std::fs::set_permissions(&script, std::fs::Permissions::from_mode(0o755)).unwrap();

        let c = carry(&home, "python3 ~/.claude/hooks/guard.py");
        assert_eq!(c.command, "python3 \"$(dirname \"$0\")/guard.py\"");
        let file = c.file.unwrap();
        assert_eq!(file.rel, PathBuf::from("guard.py"));
        assert!(file.executable);
        assert!(c.machine_only.is_none(), "{:?}", c.machine_only);

        let c = carry(
            &home,
            "python3 ~/.claude/hooks/guard.py --config ~/.config/x.json",
        );
        assert!(c.file.is_some());
        assert_eq!(c.also, vec!["~/.config/x.json".to_owned()]);
        assert_eq!(
            c.machine_only.as_deref(),
            Some("it also names ~/.config/x.json")
        );

        let refused = |command: &str| carry(&home, command).machine_only.unwrap();
        assert_eq!(
            refused("python3 ~/gone.py"),
            "~/gone.py is not on this machine"
        );
        assert_eq!(refused("bash ~/.claude"), "~/.claude is a folder");
        std::os::unix::fs::symlink(&script, home.join("link.py")).unwrap();
        assert_eq!(refused("python3 ~/link.py"), "~/link.py is a link");
        let outside = tmp.path().join("elsewhere.py");
        std::fs::write(&outside, "x\n").unwrap();
        assert_eq!(
            refused(&format!("python3 {}", outside.display())),
            format!("{} is outside your home folder", outside.display())
        );
        std::fs::write(home.join("big.py"), vec![b'a'; 300 * 1024]).unwrap();
        assert_eq!(
            refused("python3 ~/big.py"),
            "~/big.py is larger than 256 KB"
        );
        std::fs::write(home.join("bin.py"), [0u8, 1, 2]).unwrap();
        assert_eq!(refused("python3 ~/bin.py"), "~/bin.py isn't text");
        assert!(
            refused("python3 ~/x.py | tee ~/log").starts_with("its command can't be read for sure")
        );

        let plain = carry(&home, "echo done");
        assert!(plain.file.is_none() && plain.machine_only.is_none());
        assert_eq!(plain.command, "echo done");
    }

    #[cfg(unix)]
    #[test]
    fn secrets_key_files_and_scripts_using_files_beside_them_stay_here() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        std::fs::create_dir_all(home.join(".claude/hooks")).unwrap();
        let refused = |command: &str| carry(&home, command).machine_only.unwrap();
        std::fs::write(
            home.join(".claude/hooks/notify.sh"),
            "#!/bin/sh\ncurl -s -H \"Authorization: Bearer ghp_abcdefghijklmnop1234567890\" https://api.example/n\n",
        )
        .unwrap();
        let c = carry(&home, "bash ~/.claude/hooks/notify.sh");
        assert!(c.file.is_none());
        assert_eq!(
            c.machine_only.as_deref(),
            Some("~/.claude/hooks/notify.sh line 2 looks like a secret; secrets never go in git")
        );
        let lib = home.join("lib");
        std::fs::create_dir_all(&lib).unwrap();
        std::fs::write(lib.join("guard.py"), "import guardlib\nguardlib.main()\n").unwrap();
        std::fs::write(lib.join("guardlib.py"), "def main(): pass\n").unwrap();
        std::fs::write(lib.join("check.sh"), "#!/bin/sh\n. ./common.sh\n").unwrap();
        std::fs::write(lib.join("common.sh"), "x=1\n").unwrap();
        std::fs::write(lib.join("alone.py"), "import os\nprint(os.name)\n").unwrap();
        assert_eq!(
            refused("python3 ~/lib/guard.py"),
            "~/lib/guard.py uses guardlib.py beside it, which isn't carried"
        );
        assert_eq!(
            refused("bash ~/lib/check.sh"),
            "~/lib/check.sh uses common.sh beside it, which isn't carried"
        );
        assert!(carry(&home, "python3 ~/lib/alone.py").file.is_some());
        for (rel, command) in [
            (".ssh/id_ed25519", "python3 ~/.ssh/id_ed25519"),
            ("deploy.pem", "python3 ~/deploy.pem"),
            (".env.local", "bash ~/.env.local"),
            (".netrc", "bash ~/.netrc"),
            (".kube/config", "bash ~/.kube/config"),
            (".docker/config.json", "bash ~/.docker/config.json"),
            (".git-credentials", "bash ~/.git-credentials"),
            (".pgpass", "bash ~/.pgpass"),
            ("keys/id_rsa", "bash ~/keys/id_rsa"),
            (".config/gh/hosts.yml", "bash ~/.config/gh/hosts.yml"),
            ("secrets/app.KEY", "bash ~/secrets/app.KEY"),
        ] {
            let at = home.join(rel);
            std::fs::create_dir_all(at.parent().unwrap()).unwrap();
            std::fs::write(&at, "x\n").unwrap();
            assert_eq!(
                refused(command),
                format!("~/{rel} is in a place for keys and passwords"),
                "{command}"
            );
        }

        // An interpreter in a venv under the home is itself something to keep here.
        let venv = format!("{}/.venv/bin/python ~/lib/alone.py", home.display());
        let c = carry(&home, &venv);
        assert!(c.file.is_some(), "the script still comes along");
        assert_eq!(
            c.machine_only,
            Some(format!("it also names {}/.venv/bin/python", home.display()))
        );
    }

    /// Scripts and the files beside them that they use.
    const USED: &[(&str, &[&str])] = &[
        ("import guardlib\n", &["guardlib.py"]),
        ("import json, guardlib as g\n", &["guardlib.py"]),
        ("from .guardlib import x\n", &["guardlib.py"]),
        ("def f():\n    import guardlib\n", &["guardlib.py"]),
        (
            "#!/bin/sh\n. \"$(dirname \"$0\")/common.sh\"\n",
            &["common.sh"],
        ),
        ("#!/bin/bash\nsource $DIR/common\n", &["common.sh"]),
        ("const g = require('./guardlib');\n", &["guardlib.js"]),
        ("import { x } from './guardlib.mjs';\n", &["guardlib.mjs"]),
        ("import { x } from './guardlib';\n", &["guardlib.ts"]),
        (
            "#!/bin/sh\n. \"$(dirname \"$0\")/common\"\necho ok\n",
            &["common"],
        ),
        ("#!/bin/bash\nsource \"$DIR/helpers\"\n", &["helpers"]),
        (
            "rules = open(os.path.join(HERE, 'rules')).read()\n",
            &["rules"],
        ),
        (
            "t = open(os.path.join(HERE, 'message.tmpl')).read()\n",
            &["message.tmpl"],
        ),
        (
            "#!/bin/sh\n. \"$(dirname \"$0\")/notice.sh\"\n",
            &["notice.sh"],
        ),
        (
            "#!/bin/sh\n. \"$(dirname \"$0\")/readme_lib.sh\"\n",
            &["readme_lib.sh"],
        ),
        ("from . import guardlib\n", &["guardlib.py"]),
        (
            "m = importlib.import_module('guardlib')\n",
            &["guardlib.py"],
        ),
        ("m = __import__('guardlib')\n", &["guardlib.py"]),
        (
            "const g = await import('./guardlib.js');\n",
            &["guardlib.js"],
        ),
        (
            "#!/bin/sh\nexec \"$(dirname \"$0\")/run-real.sh\" \"$@\"\n",
            &["run-real.sh"],
        ),
        ("subprocess.run([HERE / 'notify.sh'])\n", &["notify.sh"]),
        ("# replaces old_guard.py\nprint(1)\n", &["old_guard.py"]),
        (
            "#!/bin/sh\n. \"$(dirname \"$0\")/lib/common.sh\"\necho ok\n",
            &["lib/common.sh"],
        ),
        (
            "#!/bin/sh\nDIR=$(cd \"$(dirname \"$0\")\" && pwd)\n. \"$DIR/lib/common\"\n",
            &["lib/common"],
        ),
        (
            "from utils.llm import ask\nprint(ask())\n",
            &["utils/llm.py", "utils/__init__.py"],
        ),
        (
            "subprocess.run([\"uv\", \"run\", str(HERE / \"utils\" / \"tts\" / \"say.py\")])\n",
            &["utils/tts/say.py"],
        ),
        ("const lib = require('./lib');\n", &["lib/index.js"]),
    ];
    /// Scripts and files beside them that they only seem to use.
    const UNUSED: &[(&str, &[&str])] = &[
        ("import json\nprint(json.dumps({}))\n", &["json.log"]),
        ("# see the README for the guard\nprint(1)\n", &["README"]),
        ("import os\nprint('ok')\n", &["os.txt", "ok"]),
        ("import sys\nprint(sys.argv)\n", &["sys.log"]),
        (
            "print(1)\n# guard.py runs first\n",
            &["guard.py.bak", "guard.py~"],
        ),
        ("print('done')\n", &["done"]),
        (
            "import sys, json\nd = json.load(sys.stdin)\nif 'rm' in d.get('command', ''):\n    sys.exit(2)\n",
            &[
                "notify.sh",
                "format.py",
                "lint.sh",
                "sys-notes.md",
                "load.py",
                "d",
                "get.sh",
            ],
        ),
        (
            "cfg = json.load(open(HERE / 'my-rules.json'))\n",
            &["rules.json"],
        ),
        ("from guardlib.sub import x\n", &["guardlib.py"]),
        ("print('format the output')\n", &["format.py"]),
        ("x = d.get('load')\n", &["load.py"]),
        (
            "print(1)\n",
            &["guard.sh.bak-2026-11-19", "LICENSE", "README.md"],
        ),
        ("p = '/usr/lib/python3/dist-packages'\n", &["lib/x.py"]),
        ("print('see utils for more')\n", &["utils/x.py"]),
    ];

    /// Files a script uses beside it, and files it only seems to.
    #[cfg(unix)]
    #[test]
    fn files_beside_a_script_are_matched_by_word_and_import() {
        for (cases, carried) in [(USED, false), (UNUSED, true)] {
            for (text, beside) in cases {
                let tmp = tempfile::tempdir().unwrap();
                let dir = tmp.path().join("home/hooks");
                std::fs::create_dir_all(&dir).unwrap();
                std::fs::write(dir.join("guard.py"), text).unwrap();
                for b in *beside {
                    let at = dir.join(b);
                    std::fs::create_dir_all(at.parent().unwrap()).unwrap();
                    std::fs::write(at, "").unwrap();
                }
                let c = carry(&tmp.path().join("home"), "python3 ~/hooks/guard.py");
                assert_eq!(
                    c.file.is_some(),
                    carried,
                    "{text:?} beside {beside:?}: {:?}",
                    c.machine_only
                );
            }
        }
    }
}
