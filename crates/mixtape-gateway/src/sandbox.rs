//! The walls around hub-run servers (decision "Hub-run servers run walled off").
//!
//! Each `kind = "hub"` server runs in a bubblewrap sandbox. It sees the system folders
//! (`/usr`, `/etc`, …) read-only, the files its command needs read-only (the executable,
//! its install tree, a script's interpreter, paths named in its arguments), and a folder of
//! its own under the hub's state folder, writable: `home` (its `HOME`, so `npx -y` and
//! `uvx` caches persist between starts) and a `work-<id>` folder per start (where it starts).
//! The hub's home is an empty tmpfs, `/tmp` is its own, and the hub's state folder, config,
//! knowledge, public skills and project repos are out of sight: a folder holding one is
//! not shown at all. It has its own user, PID, IPC, UTS and cgroup namespaces, no
//! capabilities, no new privileges, can't make further user namespaces and gets its own
//! session. The network stays on, since servers call their APIs, unless the server says
//! `network = false`: then it has only a loopback of its own.
//!
//! bubblewrap itself starts with no environment but the server's keys (so a key is never
//! in a command line); everything else the server gets, `HOME`, `PATH` and its plain
//! `env`, is set inside with `--setenv`, so no loader variable ever reaches bubblewrap.
//!
//! Every path is judged as given and with its links resolved, against the home, hidden
//! and credential paths in both forms too ([`Rules`]), so a home or state folder reached
//! through a link is walled off the same.
//!
//! The mechanism is found once when the hub starts ([`Isolation::detect`]), in system
//! folders only and only if root alone can change it. Without a bubblewrap that works here
//! the hub starts no hub-run server at all; it never runs one unwalled.

use std::ffi::{OsStr, OsString};
use std::path::{Path, PathBuf};

/// System folders every server reads, when they exist (a link, such as `/bin` to
/// `usr/bin`, is made again as a link).
const SYSTEM: &[&str] = &[
    "/usr", "/etc", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/opt",
];

/// The namespaces and limits every sandbox gets; `--share-net` is added for a server with
/// the network.
const BASE: &[&str] = &[
    "--unshare-all",
    "--unshare-user",
    "--disable-userns",
    "--die-with-parent",
    "--new-session",
    "--cap-drop",
    "ALL",
];

/// How this hub walls off its servers, found once at start.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Isolation {
    /// bubblewrap at this path, checked to build a sandbox here.
    Bwrap(PathBuf),
    /// No bubblewrap where the hub looked.
    Missing,
    /// bubblewrap is there but couldn't build a sandbox (its own words, for the log).
    Broken(String),
}

/// Where the hub looks for bubblewrap: system folders, never its PATH, which may list
/// folders the hub's own user can write.
const BWRAP: &[&str] = &["/usr/bin/bwrap", "/bin/bwrap"];

/// Whether only root can change `p`: it and every folder above it (links resolved) are
/// root's and writable by no one else.
fn roots_alone(p: &Path) -> bool {
    use std::os::unix::fs::MetadataExt as _;
    let Ok(real) = std::fs::canonicalize(p) else {
        return false;
    };
    real.ancestors()
        .all(|a| std::fs::metadata(a).is_ok_and(|m| m.uid() == 0 && m.mode() & 0o022 == 0))
}

impl Isolation {
    /// Finds bubblewrap at `chosen` (the hub's `MIXTAPE_HUB_BWRAP`, for one installed
    /// elsewhere) or in `/usr/bin` or `/bin`, and checks that it works here.
    #[must_use]
    pub fn detect(chosen: Option<&Path>) -> Self {
        match chosen {
            Some(p) => Self::check(p),
            None => BWRAP
                .iter()
                .map(Path::new)
                .find(|p| p.exists())
                .map_or(Self::Missing, Self::check),
        }
    }

    /// Checks that `bwrap` is root's alone and builds a sandbox here, with the same
    /// namespaces a server gets.
    #[must_use]
    pub fn check(bwrap: &Path) -> Self {
        if !bwrap.is_file() {
            return Self::Missing;
        }
        if !roots_alone(bwrap) {
            return Self::Broken(format!(
                "{} isn't root's alone (it, or a folder above it, can be changed by another user)",
                bwrap.display()
            ));
        }
        let mut args: Vec<OsString> = BASE.iter().map(OsString::from).collect();
        system_args(&mut args);
        for a in [
            "--share-net",
            "--proc",
            "/proc",
            "--dev",
            "/dev",
            "--tmpfs",
            "/tmp",
            "--",
            "true",
        ] {
            args.push(a.into());
        }
        let out = std::process::Command::new(bwrap)
            .args(&args)
            .env_clear()
            .env("PATH", "/usr/bin:/bin")
            .stdin(std::process::Stdio::null())
            .output();
        match out {
            Ok(o) if o.status.success() => Self::Bwrap(bwrap.to_path_buf()),
            Ok(o) => Self::Broken({
                let words = String::from_utf8_lossy(&o.stderr).trim().to_owned();
                if words.is_empty() {
                    format!("bwrap failed ({})", o.status)
                } else {
                    words.chars().take(300).collect()
                }
            }),
            Err(e) => Self::Broken(format!("can't run {}: {e}", bwrap.display())),
        }
    }

    /// For the hub's log at start.
    #[must_use]
    pub fn describe(&self) -> String {
        match self {
            Self::Bwrap(p) => {
                let version = std::process::Command::new(p)
                    .arg("--version")
                    .output()
                    .ok()
                    .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_owned())
                    .filter(|v| !v.is_empty())
                    .unwrap_or_else(|| "bubblewrap".to_owned());
                format!(
                    "hub-run MCP servers are walled off with {version} ({})",
                    p.display()
                )
            }
            Self::Missing => {
                "hub-run MCP servers won't start: bubblewrap (bwrap) isn't installed where the hub looks"
                    .to_owned()
            }
            Self::Broken(why) => format!(
                "hub-run MCP servers won't start: bubblewrap can't build a sandbox here: {why}"
            ),
        }
    }

    /// Why hub-run servers don't start, as the MCP page says it; None when they can.
    #[must_use]
    pub fn refusal(&self) -> Option<&'static str> {
        match self {
            Self::Bwrap(_) => None,
            Self::Missing => {
                Some("Not started: this hub can't isolate servers (install bubblewrap)")
            }
            Self::Broken(_) => {
                Some("Not started: this hub can't isolate servers (bubblewrap fails here)")
            }
        }
    }
}

/// How hub-run servers are walled off, and what they never see.
#[derive(Clone, Debug)]
pub struct Walls {
    pub isolation: Isolation,
    /// Folders and files no server sees, even inside a folder it may read: the hub's
    /// config, knowledge and public skills checkouts, projects folder and project repos.
    /// The hub's home and state folder are hidden whatever this holds.
    pub hidden: Vec<PathBuf>,
}

impl Default for Walls {
    /// Nothing found yet: no server starts.
    fn default() -> Self {
        Self {
            isolation: Isolation::Missing,
            hidden: Vec::new(),
        }
    }
}

/// The first executable file called `name` on `path`, skipping relative entries.
#[must_use]
pub fn find(name: &str, path: &OsStr) -> Option<PathBuf> {
    use std::os::unix::fs::PermissionsExt as _;
    std::env::split_paths(path)
        .filter(|d| d.is_absolute())
        .map(|d| d.join(name))
        .find(|p| {
            std::fs::metadata(p).is_ok_and(|m| m.is_file() && m.permissions().mode() & 0o111 != 0)
        })
}

fn in_system(p: &Path) -> bool {
    SYSTEM.iter().any(|s| p.starts_with(s))
}

/// Places in the hub's home that hold credentials: never shown, whatever names them.
const CREDENTIALS: &[&str] = &[
    ".ssh",
    ".gnupg",
    ".pki",
    ".aws",
    ".azure",
    ".kube",
    ".docker",
    ".netrc",
    ".npmrc",
    ".pypirc",
    ".git-credentials",
    ".password-store",
    ".config/sops",
    ".config/age",
    ".config/stripe",
    ".config/git",
    ".config/1Password",
    ".local/share/fish",
    ".local/share/atuin",
    ".mozilla",
    ".cargo/credentials",
    ".cargo/credentials.toml",
    ".config/gh",
    ".config/gcloud",
    ".config/op",
    ".config/rclone",
    ".config/github-copilot",
    ".config/chromium",
    ".config/google-chrome",
    ".config/BraveSoftware",
    ".config/mixtape",
    ".config/opencode",
    ".cloudflared",
    ".local/share/keyrings",
    ".local/share/opencode",
    ".local/share/amp",
    ".local/state/mixtape-client",
    ".claude",
    ".claude.json",
    ".codex",
    ".gemini",
    ".pi",
    ".t3",
    ".grok",
    ".muse",
];

/// Where the system keeps sockets, devices and kernel state: never shown through an
/// argument (a read-only mount doesn't stop connecting to a socket).
const RUNTIME: &[&str] = &[
    "/run",
    "/var/run",
    "/dev",
    "/proc",
    "/sys",
    "/tmp/.X11-unix",
];

/// The one place a server's reads are judged. The home and every hidden, credential and
/// runtime path are taken as given and with their links resolved, and every check compares
/// against all of them.
#[derive(Debug)]
pub(crate) struct Rules {
    /// The hub's home, as given and resolved.
    homes: Vec<PathBuf>,
    /// Never shown, nor anything inside or holding one.
    walled: Vec<PathBuf>,
}

/// `p` as given and, if different, with its links resolved.
fn both(p: &Path) -> Vec<PathBuf> {
    let mut v = vec![p.to_path_buf()];
    if let Ok(real) = std::fs::canonicalize(p)
        && real != p
    {
        v.push(real);
    }
    v
}

impl Rules {
    pub(crate) fn new(home: &Path, hidden: &[PathBuf]) -> Self {
        let homes = both(home);
        let above_home = |h: &Path| homes.iter().any(|home| home.starts_with(h));
        let mut walled: Vec<PathBuf> = hidden
            .iter()
            .filter(|h| h.is_absolute())
            .flat_map(|h| both(h))
            // A hidden folder holding the home (a config folder above it) would hide all;
            // the home itself is an empty tmpfs anyway.
            .filter(|h| !above_home(h))
            .collect();
        for home in &homes {
            for c in CREDENTIALS {
                walled.extend(both(&home.join(c)));
            }
        }
        for r in RUNTIME {
            walled.extend(both(Path::new(r)));
        }
        walled.sort();
        walled.dedup();
        Self { homes, walled }
    }

    /// The home, or a folder holding it.
    fn home_or_above(&self, p: &Path) -> bool {
        self.homes.iter().any(|h| h.starts_with(p))
    }

    /// Is, holds or sits inside a path no server sees.
    fn walled(&self, p: &Path) -> bool {
        self.walled
            .iter()
            .any(|h| p.starts_with(h) || h.starts_with(p))
    }

    /// A file in the home whose folder isn't [`Rules::narrow`] (`~/.netrc`,
    /// `~/.config/foo.conf`); with `loose`, only one directly in the home.
    fn loose_in_home(&self, file: &Path, loose: bool) -> bool {
        let Some(dir) = file.parent() else {
            return true;
        };
        if loose {
            self.homes.iter().any(|h| h == dir)
        } else {
            self.homes.iter().any(|h| dir.starts_with(h)) && !self.narrow(dir)
        }
    }

    /// Whether a folder is narrow enough to show a server: never the root, the hub's home
    /// or a folder holding it, and at least two levels down (inside the home, or from the
    /// root elsewhere), so `~/.local` and `~/.cargo` never are.
    fn narrow(&self, dir: &Path) -> bool {
        if self.home_or_above(dir) {
            return false;
        }
        let depth = self
            .homes
            .iter()
            .find_map(|h| dir.strip_prefix(h).ok())
            .map_or_else(
                || dir.components().count().saturating_sub(1),
                |rest| rest.components().count(),
            );
        depth >= 2
    }

    /// `path` as the server may see it, read-only, judged as named and with its links
    /// resolved: only a plain file or a folder (never a socket or device); never broad,
    /// never a file in the home outside a narrow folder (an executable, `exe`: only one
    /// directly in the home), never a walled path, one inside one or one holding one.
    /// Already visible (a system folder): nothing to add.
    fn showable(&self, path: &Path, exe: bool) -> Option<Vec<Read>> {
        let real = std::fs::canonicalize(path).ok()?;
        let kind = std::fs::metadata(&real).ok()?.file_type();
        if !(kind.is_dir() || kind.is_file()) {
            return None;
        }
        for p in [path, real.as_path()] {
            if !p.is_absolute() || self.home_or_above(p) || self.walled(p) {
                return None;
            }
            if kind.is_dir() && !in_system(p) && !self.narrow(p) {
                return None;
            }
            if kind.is_file() && self.loose_in_home(p, exe) {
                return None;
            }
        }
        let mut out = Vec::new();
        for at in [path, real.as_path()] {
            if !in_system(at) {
                out.push(Read {
                    from: real.clone(),
                    at: at.to_path_buf(),
                });
            }
        }
        Some(out)
    }

    /// The folder an executable came with: `<prefix>` for `<prefix>/bin/<exe>` (a node or
    /// python install), else its own folder, else only the file, whichever is first
    /// showable.
    fn install_tree(&self, exe: &Path) -> Vec<Read> {
        let mut candidates = Vec::new();
        if let Some(parent) = exe.parent() {
            if parent.file_name().is_some_and(|n| n == "bin")
                && let Some(prefix) = parent.parent()
            {
                candidates.push(prefix);
            }
            candidates.push(parent);
        }
        candidates.push(exe);
        candidates
            .into_iter()
            .find_map(|c| self.showable(c, true))
            .unwrap_or_default()
    }
}

/// One read-only mount: `from` (links resolved) shown at `at` (as the server names it).
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub(crate) struct Read {
    pub from: PathBuf,
    pub at: PathBuf,
}

/// A script's interpreter from its `#!` line, found on `path` for `#!/usr/bin/env <name>`.
fn interpreter(script: &Path, path: &OsStr) -> Option<PathBuf> {
    use std::io::Read as _;
    let mut head = Vec::new();
    std::fs::File::open(script)
        .ok()?
        .take(256)
        .read_to_end(&mut head)
        .ok()?;
    let line = head.strip_prefix(b"#!")?;
    let line = line.split(|b| *b == b'\n').next()?;
    let line = std::str::from_utf8(line).ok()?;
    let mut parts = line.split_whitespace();
    let first = parts.next()?;
    if Path::new(first).file_name().is_some_and(|n| n == "env") {
        let name = parts.find(|p| !p.starts_with('-') && !p.contains('='))?;
        if name.starts_with('/') {
            Some(PathBuf::from(name))
        } else {
            find(name, path)
        }
    } else {
        Some(PathBuf::from(first))
    }
}

fn expand(home: &Path, p: &str) -> Option<PathBuf> {
    if let Some(rest) = p.strip_prefix("~/") {
        Some(home.join(rest))
    } else if p.starts_with('/') {
        Some(PathBuf::from(p))
    } else {
        None
    }
}

/// What a server may read besides the system: its executable's install tree (where it is
/// found and where its links lead), its interpreter's, and each existing path its
/// arguments name, each only if [`Rules::showable`]; an argument that isn't is simply not
/// shown.
pub(crate) fn reads(
    exe: &Path,
    args: &[String],
    home: &Path,
    path: &OsStr,
    rules: &Rules,
) -> Vec<Read> {
    let mut files = vec![exe.to_path_buf()];
    if let Ok(real) = std::fs::canonicalize(exe) {
        if let Some(interp) = interpreter(&real, path) {
            if let Ok(r) = std::fs::canonicalize(&interp) {
                files.push(r);
            }
            files.push(interp);
        }
        files.push(real);
    }
    let mut out: Vec<Read> = files.iter().flat_map(|f| rules.install_tree(f)).collect();
    for a in args {
        if let Some(p) = expand(home, a)
            && let Some(r) = rules.showable(&p, false)
        {
            out.extend(r);
        }
    }
    out.sort();
    out.dedup();
    out
}

/// The child's PATH: the hub's entries it can see (system folders and what it reads),
/// nothing else.
pub(crate) fn visible_path(path: &OsStr, reads: &[Read]) -> OsString {
    let dirs: Vec<PathBuf> = std::env::split_paths(path)
        .filter(|d| d.is_absolute() && (in_system(d) || reads.iter().any(|r| d.starts_with(&r.at))))
        .collect();
    std::env::join_paths(dirs).unwrap_or_else(|_| "/usr/bin:/bin".into())
}

fn system_args(args: &mut Vec<OsString>) {
    for s in SYSTEM {
        let p = Path::new(s);
        if let Ok(target) = std::fs::read_link(p) {
            args.extend(["--symlink".into(), target.into_os_string(), (*s).into()]);
        } else if p.is_dir() {
            args.extend(["--ro-bind".into(), (*s).into(), (*s).into()]);
        }
    }
    // `/etc/resolv.conf` often points into `/run` (systemd-resolved); without it no name
    // resolves. Only that one file is shown.
    if let Ok(real) = std::fs::canonicalize("/etc/resolv.conf")
        && !in_system(&real)
    {
        args.extend([
            "--ro-bind".into(),
            real.clone().into_os_string(),
            real.into_os_string(),
        ]);
    }
}

/// Everything one start of a server needs to be walled off.
pub(crate) struct Plan<'a> {
    /// The executable, as found on the hub's PATH (absolute).
    pub exe: &'a Path,
    pub args: &'a [String],
    /// The hub's home, which the server sees empty.
    pub home: &'a Path,
    /// The server's own `HOME`, kept between starts.
    pub own_home: &'a Path,
    /// Where it starts, emptied each start.
    pub work: &'a Path,
    /// The PATH it gets (the hub's).
    pub path: &'a OsStr,
    /// Never seen: the hub's state folder and [`Walls::hidden`].
    pub hidden: &'a [PathBuf],
    /// Its plain env, set inside the sandbox (its keys come through bubblewrap's own).
    pub env: &'a [(&'a str, &'a str)],
    /// Whether it shares the hub's network.
    pub network: bool,
}

/// bubblewrap's arguments for one start, ending with the command itself: the walls, then
/// `HOME`, `PATH` (only what the child sees) and the plain env as `--setenv`.
pub(crate) fn bwrap_args(p: &Plan<'_>) -> Vec<OsString> {
    let rules = Rules::new(p.home, p.hidden);
    let reads = reads(p.exe, p.args, p.home, p.path, &rules);
    let mut a: Vec<OsString> = BASE.iter().map(OsString::from).collect();
    if p.network {
        a.push("--share-net".into());
    }
    system_args(&mut a);
    for x in ["--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp"] {
        a.push(x.into());
    }
    for home in &rules.homes {
        a.extend(["--tmpfs".into(), home.as_os_str().to_owned()]);
    }
    for r in &reads {
        a.extend([
            "--ro-bind".into(),
            r.from.as_os_str().to_owned(),
            r.at.as_os_str().to_owned(),
        ]);
    }
    // A hidden path inside a system folder is covered again.
    for h in &rules.walled {
        if !in_system(h) {
            continue;
        }
        match std::fs::metadata(h) {
            Ok(m) if m.is_dir() => a.extend(["--tmpfs".into(), h.as_os_str().to_owned()]),
            Ok(_) => a.extend([
                "--ro-bind".into(),
                "/dev/null".into(),
                h.as_os_str().to_owned(),
            ]),
            Err(_) => {}
        }
    }
    for own in [p.own_home, p.work] {
        a.extend([
            "--bind".into(),
            own.as_os_str().to_owned(),
            own.as_os_str().to_owned(),
        ]);
    }
    let path = visible_path(p.path, &reads);
    let fixed = [("HOME", p.own_home.as_os_str()), ("PATH", path.as_os_str())];
    for (k, v) in fixed
        .into_iter()
        .chain(p.env.iter().map(|(k, v)| (*k, OsStr::new(*v))))
    {
        a.extend(["--setenv".into(), k.into(), v.to_owned()]);
    }
    a.extend(["--chdir".into(), p.work.as_os_str().to_owned(), "--".into()]);
    a.push(p.exe.as_os_str().to_owned());
    a.extend(p.args.iter().map(OsString::from));
    a
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn broad_folders_are_never_shown() {
        let rules = Rules::new(Path::new("/home/u"), &[]);
        for (dir, ok) in [
            ("/", false),
            ("/home", false),
            ("/home/u", false),
            ("/home/u/.local", false),
            ("/home/u/.cargo", false),
            ("/home/u/.cargo/bin", true),
            ("/home/u/.local/share/mise/installs/node/22", true),
            ("/srv", false),
            ("/srv/tools", true),
        ] {
            assert_eq!(rules.narrow(Path::new(dir)), ok, "{dir}");
        }
    }

    fn mk(p: &Path, file: bool) {
        if file {
            std::fs::create_dir_all(p.parent().unwrap()).unwrap();
            std::fs::write(p, "x").unwrap();
        } else {
            std::fs::create_dir_all(p).unwrap();
        }
    }

    fn shown(exe: &Path, arg: &str, home: &Path, hidden: &[PathBuf]) -> Vec<Read> {
        reads(
            exe,
            &[arg.to_owned()],
            home,
            OsStr::new(""),
            &Rules::new(home, hidden),
        )
    }

    /// An argument naming something broad, hidden, a credential, a runtime path, a socket
    /// or a file directly in the home, or leading into one by a link, is never shown; a
    /// narrow folder or a file elsewhere is, as named.
    #[test]
    fn only_narrow_unhidden_paths_are_read() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().canonicalize().unwrap();
        let home = root.join("home");
        let state = home.join(".local/state/mixtape-hub");
        mk(&state.join("keystore/identity.txt"), true);
        mk(&home.join(".ssh/id_test"), true);
        mk(&home.join(".config/gh/hosts.yml"), true);
        mk(&home.join(".t3/token"), true);
        mk(&home.join(".local/share/opencode/auth.json"), true);
        mk(&home.join(".bash_history"), true);
        mk(&home.join("Projects/app/bin/server"), true);
        mk(&home.join("tools/x/readme"), true);
        mk(&root.join("elsewhere/lib"), false);
        std::os::unix::fs::symlink(&state, home.join("tools/into-state")).unwrap();
        std::os::unix::fs::symlink(home.join(".ssh/id_test"), root.join("elsewhere/lib/key"))
            .unwrap();
        std::os::unix::fs::symlink(home.join("tools/x"), root.join("elsewhere/lib/tools")).unwrap();
        let socket = root.join("elsewhere/lib/agent.sock");
        let _listener = std::os::unix::net::UnixListener::bind(&socket).unwrap();
        let hidden = [state.clone(), home.join("Projects")];
        let true_ = Path::new("/usr/bin/true");
        for a in [
            "~".to_owned(),
            "/".to_owned(),
            home.parent().unwrap().display().to_string(),
            "~/.ssh".to_owned(),
            "~/.ssh/id_test".to_owned(),
            "~/.config/gh/hosts.yml".to_owned(),
            "~/.t3/token".to_owned(),
            "~/.local/share/opencode/auth.json".to_owned(),
            "~/.bash_history".to_owned(),
            "~/.local".to_owned(),
            "~/.local/state".to_owned(),
            state.display().to_string(),
            state.join("keystore/identity.txt").display().to_string(),
            "~/tools/into-state".to_owned(),
            root.join("elsewhere/lib/key").display().to_string(),
            socket.display().to_string(),
            "~/Projects/app".to_owned(),
            "/run".to_owned(),
            "/run/user".to_owned(),
            "/var/run".to_owned(),
            "/dev/shm".to_owned(),
            "/dev/null".to_owned(),
            "/proc/self".to_owned(),
            "/sys/kernel".to_owned(),
            "--flag".to_owned(),
            "relative/path".to_owned(),
        ] {
            assert_eq!(
                shown(true_, &a, &home, &hidden),
                Vec::new(),
                "{a} is never shown"
            );
        }
        let got = reads(
            &home.join("Projects/app/bin/server"),
            &[
                "~/tools/x".to_owned(),
                root.join("elsewhere/lib/tools").display().to_string(),
            ],
            &home,
            OsStr::new(""),
            &Rules::new(&home, &hidden),
        );
        let x = home.join("tools/x");
        let link = root.join("elsewhere/lib/tools");
        assert_eq!(
            got,
            vec![
                Read {
                    from: x.clone(),
                    at: link
                },
                Read {
                    from: x.clone(),
                    at: x
                },
            ],
            "a command in a project repo isn't shown; a narrow folder is, also where a link names it"
        );
    }

    /// The same walls when the home, or the state folder, is reached through a link: a
    /// command in `~/.local/bin` never brings `<real home>/.local` (and the keystore) along.
    #[test]
    fn a_home_behind_a_link_is_walled_off_the_same() {
        let tmp = tempfile::tempdir().unwrap();
        // Not resolved first: the link is the point.
        let real_home = tmp.path().join("data/u");
        let home = tmp.path().join("home-link");
        let real_state = tmp.path().join("data/mixtape-state");
        mk(&real_home.join(".local/bin/tool"), true);
        mk(&real_home.join(".local/state"), false);
        mk(&real_state.join("keystore/identity.txt"), true);
        mk(&real_home.join(".ssh/id_test"), true);
        std::os::unix::fs::symlink(&real_home, &home).unwrap();
        std::os::unix::fs::symlink(&real_state, real_home.join(".local/state/mixtape-hub"))
            .unwrap();
        // As mixtape-hub passes them: through the home as it is named.
        let hidden = [home.join(".local/state/mixtape-hub")];
        let rules = Rules::new(&home, &hidden);
        let got = reads(
            &home.join(".local/bin/tool"),
            &[],
            &home,
            OsStr::new(""),
            &rules,
        );
        for r in &got {
            for p in [&r.from, &r.at] {
                assert!(
                    !p.ends_with(".local") && !p.starts_with(&real_state),
                    "{got:?}"
                );
            }
        }
        assert!(
            got.iter().all(|r| r.from == real_home.join(".local/bin")),
            "only ~/.local/bin, as named and resolved: {got:?}"
        );
        for a in [
            real_home.display().to_string(),
            real_home.join(".local").display().to_string(),
            real_home.join(".local/state").display().to_string(),
            real_home.join(".ssh/id_test").display().to_string(),
            real_state.display().to_string(),
            real_state
                .join("keystore/identity.txt")
                .display()
                .to_string(),
        ] {
            assert_eq!(
                shown(Path::new("/usr/bin/true"), &a, &home, &hidden),
                Vec::new(),
                "{a} is never shown"
            );
        }
        let args = bwrap_args(&Plan {
            exe: &home.join(".local/bin/tool"),
            args: &[],
            home: &home,
            own_home: &tmp.path().join("own"),
            work: &tmp.path().join("work"),
            path: OsStr::new("/usr/bin"),
            hidden: &hidden,
            env: &[],
            network: true,
        });
        let tmpfs: Vec<&OsString> = args
            .windows(2)
            .filter(|w| w[0] == "--tmpfs")
            .map(|w| &w[1])
            .collect();
        assert!(tmpfs.contains(&&home.clone().into_os_string()));
        assert!(
            tmpfs.contains(&&real_home.clone().into_os_string()),
            "the real home is an empty tmpfs too: {args:?}"
        );
    }

    /// A file in the home is shown only from a narrow folder (`~/tools/x/readme`, not
    /// `~/.config/foo.conf`); the newer credential stores never are.
    #[test]
    fn files_in_the_home_need_a_narrow_folder() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap().join("home");
        for f in [
            ".config/foo.conf",
            "secret.txt",
            "tools/x/readme",
            ".config/sops/age/keys.txt",
            ".config/age/key.txt",
            ".config/git/credentials",
            ".config/1Password/settings.json",
            ".local/share/atuin/key",
            ".local/share/fish/fish_history",
            ".password-store/x/y.gpg",
            "bin/tool",
        ] {
            mk(&home.join(f), true);
        }
        let shown_at = |f: &str| {
            reads(
                Path::new("/usr/bin/true"),
                &[format!("~/{f}")],
                &home,
                OsStr::new(""),
                &Rules::new(&home, &[]),
            )
        };
        for f in [
            ".config/foo.conf",
            "secret.txt",
            "bin/tool",
            ".config/sops/age/keys.txt",
            ".config/age/key.txt",
            ".config/git/credentials",
            ".config/1Password/settings.json",
            ".local/share/atuin/key",
            ".local/share/fish/fish_history",
            ".password-store/x/y.gpg",
        ] {
            assert_eq!(shown_at(f), Vec::new(), "~/{f} is never shown");
        }
        let readme = home.join("tools/x/readme");
        assert_eq!(
            shown_at("tools/x/readme"),
            [Read {
                from: readme.clone(),
                at: readme
            }]
        );
        // An executable is still shown from a one-level folder: it must run.
        let rules = Rules::new(&home, &[]);
        let tool = home.join("bin/tool");
        assert_eq!(
            reads(&tool, &[], &home, OsStr::new(""), &rules),
            [Read {
                from: tool.clone(),
                at: tool
            }]
        );
    }

    #[test]
    fn the_network_and_env_are_as_the_server_says() {
        let tmp = tempfile::tempdir().unwrap();
        let plan = |network| {
            bwrap_args(&Plan {
                exe: Path::new("/usr/bin/true"),
                args: &[],
                home: &tmp.path().join("home"),
                own_home: &tmp.path().join("own"),
                work: &tmp.path().join("work"),
                path: OsStr::new("/usr/bin:/home/u/bin"),
                hidden: &[],
                env: &[("MODE", "read")],
                network,
            })
        };
        assert!(plan(true).iter().any(|a| a == "--share-net"));
        let off = plan(false);
        assert!(!off.iter().any(|a| a == "--share-net"), "{off:?}");
        assert!(off.iter().any(|a| a == "--unshare-all"));
        let set: Vec<(&OsString, &OsString)> = off
            .windows(3)
            .filter(|w| w[0] == "--setenv")
            .map(|w| (&w[1], &w[2]))
            .collect();
        let own = tmp.path().join("own").into_os_string();
        assert_eq!(
            set,
            [
                (&"HOME".into(), &own),
                (&"PATH".into(), &"/usr/bin".into()),
                (&"MODE".into(), &"read".into())
            ]
        );
        let dash = off.iter().position(|a| a == "--").unwrap();
        assert_eq!(off[..dash].iter().filter(|a| *a == "--setenv").count(), 3);
    }

    #[test]
    fn the_path_holds_only_what_the_server_sees() {
        let reads = vec![Read {
            from: PathBuf::from("/home/u/.local/share/mise/installs/node/22"),
            at: PathBuf::from("/home/u/.local/share/mise/installs/node/22"),
        }];
        let path = OsStr::new(
            "/home/u/.cargo/bin:/home/u/.local/share/mise/installs/node/22/bin:relative:/usr/bin:/bin",
        );
        assert_eq!(
            visible_path(path, &reads),
            OsStr::new("/home/u/.local/share/mise/installs/node/22/bin:/usr/bin:/bin")
        );
    }

    /// bubblewrap is used only from a place root alone can change, never from the PATH.
    #[test]
    fn only_a_bubblewrap_root_alone_can_change_is_used() {
        let tmp = tempfile::tempdir().unwrap();
        let fake = tmp.path().join("bwrap");
        std::fs::write(&fake, "#!/bin/sh\nexec \"$@\"\n").unwrap();
        {
            use std::os::unix::fs::PermissionsExt as _;
            std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
        }
        let got = Isolation::detect(Some(&fake));
        assert!(
            matches!(&got, Isolation::Broken(why) if why.contains("root's alone")),
            "{got:?}"
        );
        assert_eq!(
            Isolation::detect(Some(Path::new("/nonexistent/bwrap"))),
            Isolation::Missing
        );
        // A root-owned program that isn't bubblewrap fails the trial run.
        assert!(matches!(
            Isolation::check(Path::new("/usr/bin/false")),
            Isolation::Broken(_)
        ));
    }
}
