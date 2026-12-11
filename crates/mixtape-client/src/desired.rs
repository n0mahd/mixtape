//! What should be installed for this login, read from the local copies: global skills,
//! where each goes (`mixtape/placements.toml`), the global instructions, the global hooks,
//! slash commands, subagents and the MCP servers.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};

use mixtape_core::catalog::hook_command::{self, PathAt};
use mixtape_core::catalog::mcp::{GatewayMode, LocalServer};
use mixtape_core::catalog::mcp_gateway::GatewayServer;
use mixtape_core::catalog::{
    ClaudeAgentsMd, DefKind, Definition, HookManifest, MCP_FILE, MachineMode, PLACEMENTS_FILE,
    Placement, Placements,
};
use mixtape_core::distribution::{ProblemKind, ReportedProblem};
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_fs::library::LibraryError;
use mixtape_harness::hooks::ManagedHook;

const MAX_HOOK_TOML: u64 = 64 * 1024;

/// The servers in `mcp.toml`.
#[derive(Clone, Debug, Default)]
pub struct McpDesired {
    /// How gateway servers are wired into harnesses (`per-server` or `unified`).
    pub gateway_mode: GatewayMode,
    pub servers: Vec<LocalServer>,
    /// Hub and remote servers, reached through the hub's gateway.
    pub gateway: Vec<GatewayServer>,
    /// Servers whose definition is broken: what Mixtape wrote for them stays as it is.
    pub skipped: BTreeSet<String>,
    /// This login's gateway token files and the gateway's address, when mxtp has a
    /// token. Without one, the gateway entries Mixtape wrote before stay as they are.
    pub access: Option<crate::gateway::Access>,
    /// This machine's name, which a gateway server's `machines` list is matched against.
    pub machine: String,
}

/// One hook and the harnesses it is limited to (None: all that have its event).
#[derive(Clone, Debug)]
pub struct HookSpec {
    pub hook: ManagedHook,
    pub harnesses: Option<Vec<HarnessKind>>,
    /// The machines it is limited to (`machines` in `hook.toml`). None: every machine.
    pub machines: Option<Vec<String>>,
    /// What its one-line `run.sh` needs from outside its folder.
    pub needs: Needs,
}

/// What a wrapper `run.sh` (one command line) needs from outside the hook's folder.
#[derive(Clone, Debug, Default)]
pub struct Needs {
    /// Every file it runs from outside the folder.
    pub scripts: Vec<Wrapped>,
    /// Other local paths it names.
    pub paths: Vec<PathAt>,
    /// Why Mixtape can't tell all it needs, when the line names local paths it can't read
    /// for sure.
    pub unsure: Option<String>,
}

/// A file a wrapper `run.sh` runs from outside the hook's folder.
#[derive(Clone, Debug)]
pub struct Wrapped {
    pub path: PathAt,
    /// Run by an interpreter (`python3 x.py`), so it need only be a file.
    pub interpreter: bool,
}

/// Where a path a command names is on this machine; None for one in the hook's folder.
fn resolve(home: &Path, path: &PathAt) -> Option<PathBuf> {
    match path {
        PathAt::Home(rest) => Some(home.join(rest)),
        PathAt::Absolute(p) => Some(PathBuf::from(p)),
        PathAt::Own(_) => None,
    }
}

/// A slash command or subagent in the knowledge copy.
#[derive(Clone, Debug)]
pub struct Def {
    /// Its file in the knowledge copy.
    pub path: PathBuf,
    pub def: Definition,
}

#[derive(Clone, Debug, Default)]
pub struct Desired {
    /// Skill name → its folder in a local copy.
    pub skills: BTreeMap<String, PathBuf>,
    /// Skills known to Mixtape that were intentionally excluded on this machine (missing
    /// `requires`, `machines-off`, or local overrides), so stale adopted symlinks in unused
    /// skill folders are pruned cleanly.
    pub excluded_skills: BTreeSet<String>,
    /// Global skills whose `requires` CLI/path entries are missing on this machine (skill
    /// name → missing requirement names), populated by [`Self::keep_what_runs_here`] even
    /// when `machines-on` keeps the skill installed.
    pub missing_requires: BTreeMap<String, Vec<String>>,
    /// This machine's paired name (populated by [`Self::keep_what_runs_here`]).
    pub machine: String,
    /// Where each skill goes. Only exceptions are listed.
    pub placements: Placements,
    /// `mixtape/placements.toml` couldn't be read. No skill link or switch changes then, so
    /// a typo can't strip every skill; the reason is in `problems`.
    pub placements_invalid: bool,
    /// The global `AGENTS.md` in the knowledge copy.
    pub instructions: Option<PathBuf>,
    /// The owner's choice for when Claude Code reads a project's `AGENTS.md`; `None`
    /// leaves Claude Code's setting as it is.
    pub claude_agents_md: Option<ClaudeAgentsMd>,
    pub hooks: Vec<HookSpec>,
    /// Slash commands, by name (the file's stem).
    pub commands: BTreeMap<String, Def>,
    /// Subagents, by name (the file's stem).
    pub agents: BTreeMap<String, Def>,
    /// None when `mcp.toml` as a whole can't be read: Mixtape's MCP entries then stay as
    /// they are. No file is an empty list.
    pub mcp: Option<McpDesired>,
    /// T3 Code themes (slug → validated JSON bytes from the knowledge copy or built-ins).
    pub t3_themes: BTreeMap<String, Vec<u8>>,
    /// Optional T3 Code `keybindings.json` in the knowledge copy.
    pub t3_keybindings: Option<PathBuf>,
    /// `t3/keybindings.json` exists in the knowledge copy but was invalid or skipped, so an
    /// existing Mixtape link is left alone rather than removed.
    pub t3_keybindings_invalid: bool,
    pub problems: Vec<String>,
    /// The kinds of those of `problems` whose kind is known (a skill skipped).
    pub typed: Vec<ReportedProblem>,
}

impl Desired {
    /// Where a global skill goes; the default when it isn't listed or isn't a valid name.
    #[must_use]
    pub fn placement(&self, name: &str) -> Placement {
        Slug::new(name)
            .ok()
            .and_then(|s| self.placements.global.get(&s).cloned())
            .unwrap_or_default()
    }

    /// The commands or the subagents.
    #[must_use]
    pub const fn defs(&self, kind: DefKind) -> &BTreeMap<String, Def> {
        match kind {
            DefKind::Command => &self.commands,
            DefKind::Agent => &self.agents,
        }
    }

    /// Where a command or subagent goes; the default when it isn't listed.
    #[must_use]
    pub fn def_placement(&self, kind: DefKind, name: &str) -> Placement {
        Slug::new(name).map_or_else(
            |_| Placement::default(),
            |s| self.placements.of_def(kind, &s).clone(),
        )
    }

    /// Keeps only the hooks and skills that can run on this machine (`machine`, the name
    /// it was paired under). A hook limited to other machines, or a skill explicitly
    /// turned off for this machine (`machines-off`), goes silently. A skill explicitly
    /// turned on for this machine (`machines-on`) stays even when `requires` entries are
    /// missing here. Otherwise (`auto`), a hook whose wrapper runs a missing file, or a
    /// skill whose `requires` CLI/path is missing here, goes with a non-fault line saying
    /// so (returned).
    pub fn keep_what_runs_here(&mut self, home: &Path, machine: &str) -> Vec<ReportedProblem> {
        machine.clone_into(&mut self.machine);
        let mut skipped = Vec::new();
        self.hooks.retain(|h| {
            if h.machines.as_ref().is_some_and(|m| {
                !m.iter()
                    .any(|x| x.trim().eq_ignore_ascii_case(machine.trim()))
            }) {
                return false;
            }
            match missing_here(home, h) {
                None => true,
                Some(why) => {
                    skipped.push(ReportedProblem {
                        kind: ProblemKind::HookSkipped {
                            name: h.hook.name.to_string(),
                        },
                        text: format!("hook {} skipped here: {why}", h.hook.name),
                    });
                    false
                }
            }
        });
        self.missing_requires.clear();
        let path_env = std::env::var_os("PATH");
        let placements_valid = !self.placements_invalid;
        let placements = &self.placements;
        let excluded = &mut self.excluded_skills;
        let missing_requires = &mut self.missing_requires;
        self.skills.retain(|name, dir| {
            let mode = if placements_valid {
                Slug::new(name.as_str())
                    .ok()
                    .and_then(|s| placements.global.get(&s))
                    .map_or(MachineMode::Auto, |p| p.machine_mode(machine))
            } else {
                MachineMode::Auto
            };
            let missing = missing_skill_requires(home, dir, path_env.as_deref());
            if !missing.is_empty() {
                missing_requires.insert(name.clone(), missing.clone());
            }
            match mode {
                MachineMode::Off => {
                    excluded.insert(name.clone());
                    false
                }
                MachineMode::On => true,
                MachineMode::Auto => {
                    if missing.is_empty() {
                        true
                    } else {
                        excluded.insert(name.clone());
                        skipped.push(ReportedProblem {
                            kind: ProblemKind::SkillSkipped { name: name.clone() },
                            text: format!(
                                "skill {name} skipped here: requires {} (not installed)",
                                missing.join(", ")
                            ),
                        });
                        false
                    }
                }
            }
        });
        skipped
    }

    /// The hooks one harness should get.
    #[must_use]
    pub fn hooks_for(&self, kind: HarnessKind) -> Vec<ManagedHook> {
        self.hooks
            .iter()
            .filter(|h| h.harnesses.as_ref().is_none_or(|l| l.contains(&kind)))
            .map(|h| h.hook.clone())
            .collect()
    }
}

const MAX_SKILL_MD: u64 = 256 * 1024;

/// Any `requires` entries in `skill_dir/SKILL.md` that aren't present on this machine.
fn missing_skill_requires(
    home: &Path,
    skill_dir: &Path,
    path_env: Option<&std::ffi::OsStr>,
) -> Vec<String> {
    let md = skill_dir.join("SKILL.md");
    let Ok(meta) = fs::metadata(&md) else {
        return Vec::new();
    };
    if !meta.is_file() || meta.len() > MAX_SKILL_MD {
        return Vec::new();
    }
    let Ok(text) = fs::read_to_string(&md) else {
        return Vec::new();
    };
    let Ok(fm) = mixtape_fs::parse_skill_frontmatter(&text) else {
        return Vec::new();
    };
    fm.requires
        .into_iter()
        .filter(|req| !has_requirement(req, home, path_env))
        .collect()
}

/// Whether one skill requirement is satisfied on this machine.
///
/// Entries containing `/` are checked as paths (expanding leading `~/` or `$HOME/`); bare
/// names (such as `ardia`) are looked up as executables on `PATH` plus common user/Homebrew
/// bin folders that systemd timers and launchd agents omit from `PATH`.
fn has_requirement(req: &str, home: &Path, path_env: Option<&std::ffi::OsStr>) -> bool {
    if req.contains('/') {
        let home_str = home.to_string_lossy();
        let expanded = mixtape_core::catalog::mcp::expand_home(req, &home_str);
        return crate::fsx::missing_here(Path::new(&expanded), crate::fsx::Need::Exists).is_none();
    }
    let dirs = crate::fsx::path_dirs_with_extras(
        path_env,
        [
            home.join(".local/bin"),
            PathBuf::from("/opt/homebrew/bin"),
            PathBuf::from("/usr/local/bin"),
        ],
    );
    crate::fsx::find_in_dirs(req, &dirs).is_some()
}

/// Folders under `dir` (in the repo or checkout at `repo`) that hold a `SKILL.md`, by
/// name. Names that aren't slugs are reported and skipped.
pub(crate) fn skills_in(
    dir: &Path,
    repo: &Path,
    problems: &mut Vec<ReportedProblem>,
) -> BTreeMap<String, PathBuf> {
    let mut skipped = |name: &str, text: String| {
        problems.push(ReportedProblem {
            kind: ProblemKind::SkillSkipped {
                name: name.to_owned(),
            },
            text,
        });
    };
    let mut out = BTreeMap::new();
    for entry in fs::read_dir(dir).into_iter().flatten().flatten() {
        let Ok(name) = entry.file_name().into_string() else {
            continue;
        };
        let path = entry.path();
        if name.starts_with('.') {
            continue;
        }
        let link = fs::symlink_metadata(&path).is_ok_and(|m| m.file_type().is_symlink());
        let has_entry = fs::symlink_metadata(path.join("SKILL.md")).is_ok();
        if !link && (!mixtape_fs::library::is_real_dir(&path) || !has_entry) {
            // Not a skill at all (a stray file or a folder without SKILL.md).
            continue;
        }
        // The installable rule (mixtape-fs): a real folder whose links all stay inside it,
        // or lead to a plain file elsewhere in the same repo.
        if let Err(why) = mixtape_fs::library::installable_folder(&path, "SKILL.md", Some(repo)) {
            skipped(&name, format!("skill {name} skipped: {why}"));
            continue;
        }
        if Slug::new(name.as_str()).is_err() {
            skipped(
                &name,
                format!("skill folder {name:?} skipped: its name isn't lowercase-with-hyphens"),
            );
            continue;
        }
        if name == mixtape_harness::mcp::CLAUDE_PLUGIN {
            skipped(
                &name,
                format!(
                    "skill {name} skipped: the name is kept for Mixtape's MCP plugin in Claude Code"
                ),
            );
            continue;
        }
        out.insert(name, path);
    }
    out
}

/// Regular `<name>.md` files directly under `dir`, by stem: each must pass the
/// installable rule for text (`mixtape_fs::library::installable_text`: no link out, UTF-8,
/// bounded), match the bytes pinned by the update, and parse. Hidden files are skipped;
/// links, other names, unpinned bytes and files that don't parse are reported and skipped.
fn defs_in(
    dir: &Path,
    kind: DefKind,
    committed: &Committed,
    problems: &mut Vec<String>,
) -> BTreeMap<String, Def> {
    let noun = kind.noun();
    let store_dir = kind.store_dir();
    let mut out = BTreeMap::new();
    for entry in fs::read_dir(dir).into_iter().flatten().flatten() {
        let Ok(name) = entry.file_name().into_string() else {
            continue;
        };
        let Some(stem) = name.strip_suffix(".md") else {
            continue;
        };
        if name.starts_with('.') {
            continue;
        }
        let path = entry.path();
        let text = match mixtape_fs::library::installable_text(&path, dir) {
            Ok(text) => text,
            Err(why) => {
                problems.push(format!("{noun} {name} skipped: {why}"));
                continue;
            }
        };
        if Slug::new(stem).is_err() {
            problems.push(format!(
                "{noun} {name} skipped: its name isn't lowercase-with-hyphens"
            ));
            continue;
        }
        // A command or subagent is what the agent reads as its instructions: held to the
        // pinned bytes.
        if let Err(why) = committed.check(
            &format!("{store_dir}/{name}"),
            text.as_bytes(),
            mixtape_fs::library::MAX_DEFINITION,
        ) {
            problems.push(format!("{noun} {name} skipped: {why}"));
            continue;
        }
        match mixtape_harness::commands::parse(&text) {
            Ok(def) => {
                out.insert(stem.to_owned(), Def { path, def });
            }
            Err(why) => problems.push(format!("{noun} {name} skipped: {why}")),
        }
    }
    out
}

fn hook(dir: &Path, name: &str, committed: &Committed) -> Result<Option<HookSpec>, String> {
    let slug = Slug::new(name).map_err(|e| e.to_string())?;
    let file = dir.join("hook.toml");
    mixtape_fs::library::installable_file(&file, dir)
        .map_err(|why| format!("its hook.toml: {why}"))?;
    if fs::metadata(&file).map_or(true, |m| m.len() > MAX_HOOK_TOML) {
        return Err("hook.toml is larger than 64 KiB".to_owned());
    }
    let text = fs::read_to_string(&file).map_err(|e| e.to_string())?;
    committed.check(
        &format!("hooks/{name}/hook.toml"),
        text.as_bytes(),
        MAX_HOOK_TOML,
    )?;
    let manifest: HookManifest = toml::from_str(&text).map_err(|e| e.message().to_owned())?;
    if !manifest.enabled {
        return Ok(None);
    }
    let run = manifest.run.as_str();
    if run.is_empty() || run.contains('/') || run.starts_with('.') {
        return Err(format!(
            "`run = {run:?}` must name a file in the hook's folder"
        ));
    }
    let script = dir.join(run);
    let Ok(meta) = fs::symlink_metadata(&script) else {
        return Err(format!("its script {run} is missing"));
    };
    if meta.file_type().is_symlink() {
        return Err("its script is a link, so machines will skip this hook".to_owned());
    }
    if !meta.is_file() {
        return Err(format!("its script {run} is missing"));
    }
    // What runs must be exactly what the update shows: no file in the folder may point
    // elsewhere, even inside it, since a change there wouldn't look like a change to this
    // hook (the strict form of the installable rule in mixtape_fs::library).
    if let Some(link) = mixtape_fs::library::links_in(dir)?.first() {
        return Err(format!(
            "its folder holds a link ({}), so machines will skip this hook",
            link.display()
        ));
    }
    // The script and every file beside it (a helper it reads or sources) hold the bytes the
    // update pins.
    let mut needs = Needs::default();
    let mut own: Vec<String> = Vec::new();
    for entry in fs::read_dir(dir).map_err(|e| e.to_string())?.flatten() {
        let Ok(file) = entry.file_name().into_string() else {
            return Err("its folder holds a file name that isn't UTF-8".to_owned());
        };
        if file == "hook.toml" || !entry.file_type().is_ok_and(|t| t.is_file()) {
            continue;
        }
        let bytes = fs::read(entry.path()).map_err(|e| e.to_string())?;
        committed.check(
            &format!("hooks/{name}/{file}"),
            &bytes,
            mixtape_fs::library::MAX_BYTES,
        )?;
        if file == run {
            (needs, own) = wrapper_needs(&bytes);
        }
    }
    if !crate::fsx::is_executable_meta(&meta) {
        return Err(format!(
            "its script {run} isn't executable (mark it with chmod +x and commit)"
        ));
    }
    // A wrapper calling its own copy needs that copy in the folder.
    if let Some(gone) = own
        .iter()
        .find(|f| !fs::symlink_metadata(dir.join(f)).is_ok_and(|m| m.is_file()))
    {
        return Err(format!("its {run} calls {gone}, which isn't in its folder"));
    }
    if manifest.machines.as_ref().is_some_and(Vec::is_empty) {
        return Err("its machines list is empty, so it would run on no machine".to_owned());
    }
    Ok(Some(HookSpec {
        hook: ManagedHook {
            name: slug,
            event: manifest.event,
            matcher: manifest.matcher,
            script: script.to_string_lossy().into_owned(),
            timeout: manifest.timeout,
            replaces: manifest.replaces,
        },
        harnesses: manifest.harnesses,
        machines: manifest.machines,
        needs,
    }))
}

/// What a one-line wrapper script needs from outside its folder, and the files of its own
/// folder it calls. Nothing for any other script.
fn wrapper_needs(script: &[u8]) -> (Needs, Vec<String>) {
    let Some(line) = std::str::from_utf8(script)
        .ok()
        .and_then(hook_command::wrapper_line)
    else {
        return (Needs::default(), Vec::new());
    };
    let read = hook_command::read(line);
    let mut needs = Needs {
        unsure: read.unclear.clone().filter(|_| !read.outside().is_empty()),
        paths: read.also_at.clone(),
        scripts: Vec::new(),
    };
    let mut own = Vec::new();
    for s in read.scripts {
        match s.path {
            PathAt::Own(f) => own.push(f),
            path => needs.scripts.push(Wrapped {
                path,
                interpreter: s.interpreter,
            }),
        }
    }
    (needs, own)
}

/// Why a hook can't run on this machine, if it can't: a file its wrapper runs is missing
/// or not runnable; or, for a hook meant for every machine, a path its line names is
/// missing, or Mixtape can't tell what it needs.
fn missing_here(home: &Path, h: &HookSpec) -> Option<String> {
    for w in &h.needs.scripts {
        let at = resolve(home, &w.path)?;
        let need = if w.interpreter {
            crate::fsx::Need::File
        } else {
            crate::fsx::Need::Runnable
        };
        if let Some(why) = crate::fsx::missing_here(&at, need) {
            return Some(format!("{} {why}", w.path.shown()));
        }
    }
    if h.machines.is_some() {
        // Limited to machines the owner chose, this one among them: its other paths are
        // the owner's to keep there (a log file may not exist yet).
        return None;
    }
    if let Some(why) = &h.needs.unsure {
        return Some(format!(
            "Mixtape can't tell what its command needs ({why}); limit it with machines in hook.toml"
        ));
    }
    h.needs.paths.iter().find_map(|p| {
        let at = resolve(home, p)?;
        crate::fsx::missing_here(&at, crate::fsx::Need::Exists)
            .map(|why| format!("{} {why}", p.shown()))
    })
}

/// The commit a copy is checked out at, when it is a git checkout (every copy mxtp
/// makes is), so files that run can be held to the exact bytes the update pins.
///
/// The commit's whole tree is listed once (one `git ls-tree`), and a file's bytes are held
/// to the blob id the tree names for it: git's own hash of `blob <length>\0<bytes>`,
/// computed here. The signed tree hash pins every blob id in it, so this is the same
/// byte-for-byte check as reading each blob back, without three git runs per file. A tree
/// that can't be listed that way (a name that isn't UTF-8) falls back to reading each blob.
pub(crate) struct Committed(Option<Pinned>);

pub(crate) struct Pinned {
    repo: mixtape_git::Repo,
    commit: String,
    /// Every file in the commit's tree, by path from its top: its blob id.
    blobs: Option<BTreeMap<String, String>>,
}

/// Git's id for a blob holding `bytes`, in the repo's hash (`len` hex digits: 40 for
/// SHA-1, 64 for SHA-256). None for any other length.
pub(crate) fn blob_id(bytes: &[u8], len: usize) -> Option<String> {
    use sha2::Digest as _;
    use std::fmt::Write as _;
    let header = format!("blob {}\0", bytes.len());
    let digest: Vec<u8> = match len {
        40 => {
            let mut h = sha1::Sha1::new();
            h.update(header.as_bytes());
            h.update(bytes);
            h.finalize().to_vec()
        }
        64 => {
            let mut h = sha2::Sha256::new();
            h.update(header.as_bytes());
            h.update(bytes);
            h.finalize().to_vec()
        }
        _ => return None,
    };
    Some(digest.iter().fold(String::new(), |mut out, b| {
        let _ = write!(out, "{b:02x}");
        out
    }))
}

impl Committed {
    pub(crate) fn of(dir: &Path) -> Self {
        Self(mixtape_git::Repo::open(dir).ok().and_then(|repo| {
            let (commit, tree) = repo.head().ok()?;
            let blobs = repo.list_tree(&tree).ok().map(|entries| {
                entries
                    .into_iter()
                    // Files and links, as `file_at` reads them; not submodules.
                    .filter(|(mode, ..)| mode.starts_with("100") || mode == "120000")
                    .map(|(_, oid, path)| (path, oid))
                    .collect()
            });
            Some(Pinned {
                repo,
                commit,
                blobs,
            })
        }))
    }

    /// Ok when `bytes` (read from `rel` on disk) are exactly what the commit holds there.
    /// A copy that isn't a checkout at a commit can't be held to it, so it fails; so does
    /// a file over `max` bytes.
    pub(crate) fn check(&self, rel: &str, bytes: &[u8], max: u64) -> Result<(), String> {
        let Some(pinned) = &self.0 else {
            return Err(format!(
                "{rel} can't be checked against the update (its copy isn't a git checkout at a commit), so this machine refuses it"
            ));
        };
        let refused = || {
            format!("{rel} on disk isn't exactly what the update pins, so this machine refuses it")
        };
        if bytes.len() as u64 > max {
            return Err(refused());
        }
        let same = match &pinned.blobs {
            Some(blobs) => blobs
                .get(rel)
                .is_some_and(|oid| blob_id(bytes, oid.len()).as_deref() == Some(oid.as_str())),
            None => matches!(
                pinned.repo.file_at(&pinned.commit, rel, max),
                Ok(Some(blob)) if blob == bytes
            ),
        };
        if same { Ok(()) } else { Err(refused()) }
    }
}

/// A name at the top of the knowledge copy that is `want` in another case, which a disk
/// that ignores case would read as `want`.
fn case_variant(knowledge: &Path, want: &str) -> Option<String> {
    fs::read_dir(knowledge)
        .into_iter()
        .flatten()
        .flatten()
        .filter_map(|e| e.file_name().into_string().ok())
        .find(|n| n != want && n.eq_ignore_ascii_case(want))
}

/// `mcp.toml` in the knowledge copy. Each bad server is reported and skipped.
fn mcp(knowledge: &Path, committed: &Committed, problems: &mut Vec<String>) -> Option<McpDesired> {
    if case_variant(knowledge, MCP_FILE).is_some() {
        problems.push(
            "the update holds a file named like mcp.toml in another case, so this machine refuses MCP servers; they stay as they are"
                .to_owned(),
        );
        return None;
    }
    let file = knowledge.join(MCP_FILE);
    let meta = match fs::symlink_metadata(&file) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Some(McpDesired::default()),
        Err(e) => {
            problems.push(format!(
                "mcp.toml can't be read ({e}); MCP servers left as they are"
            ));
            return None;
        }
        Ok(m) => m,
    };
    if meta.file_type().is_symlink() {
        // What runs must be what the owner checked: a link could point anywhere.
        problems.push(
            "mcp.toml is a link, so this machine refuses it; MCP servers left as they are"
                .to_owned(),
        );
        return None;
    }
    if !meta.is_file() || meta.len() > mixtape_core::catalog::mcp::MCP_MAX_BYTES {
        problems
            .push("mcp.toml isn't a regular file of at most 256 KiB, so this machine refuses it; MCP servers left as they are".to_owned());
        return None;
    }
    let text = match fs::read_to_string(&file)
        .map_err(|e| e.to_string())
        .and_then(|t| {
            committed
                .check(
                    MCP_FILE,
                    t.as_bytes(),
                    mixtape_core::catalog::mcp::MCP_MAX_BYTES,
                )
                .map(|()| t)
        }) {
        Ok(t) => t,
        Err(e) => {
            problems.push(format!(
                "mcp.toml was refused ({e}); MCP servers left as they are"
            ));
            return None;
        }
    };
    match mixtape_fs::mcp::parse_mcp(&text) {
        Ok(list) => {
            for (name, message) in list.problems {
                problems.push(format!("MCP server {name} skipped: {message}"));
            }
            Some(McpDesired {
                gateway_mode: list.gateway_mode,
                servers: list.servers,
                gateway: list.gateway,
                skipped: list.skipped,
                access: None,
                machine: String::new(),
            })
        }
        Err(e) => {
            problems.push(format!(
                "mcp.toml isn't valid ({e}); MCP servers left as they are"
            ));
            None
        }
    }
}

/// Reads the desired state from the knowledge copy and the public skills copy.
/// Knowledge wins when both have a skill of the same name.
#[must_use]
pub fn read(knowledge: Option<&Path>, public_skills: Option<&Path>) -> Desired {
    let mut d = Desired::default();
    let mut typed = Vec::new();
    let private = knowledge.map_or_else(BTreeMap::new, |k| {
        skills_in(&k.join("skills"), k, &mut typed)
    });
    let public = public_skills.map(|p| (p, skills_in(p, p, &mut typed)));
    d.problems.extend(typed.iter().map(|p| p.text.clone()));
    d.typed = typed;
    if let Some((_, public)) = public {
        for (name, path) in public {
            if private.contains_key(&name) {
                d.problems.push(format!(
                    "skill {name} is in both the knowledge repo and the public skills repo; using the knowledge repo's"
                ));
            } else {
                d.skills.insert(name, path);
            }
        }
    }
    d.skills.extend(private);

    let Some(knowledge) = knowledge else {
        return d;
    };
    // One reader for the whole file, skills and instructions alike: only a missing file
    // means the defaults; anything else wrong changes no skill link, switch or setting.
    match mixtape_fs::library::read_placements(knowledge) {
        Ok((placements, _)) => {
            d.claude_agents_md = placements.instructions.claude_reads_agents_md;
            d.placements = placements;
        }
        Err(e) => {
            d.placements_invalid = true;
            let why = match e {
                LibraryError::Invalid(_) | LibraryError::Symlink(_) => e.to_string(),
                other => format!("{PLACEMENTS_FILE} can't be read: {other}"),
            };
            d.problems.push(format!(
                "{why}; no skill, command or subagent links, switches or Claude Code setting change until it is fixed"
            ));
        }
    }
    let agents = knowledge.join("AGENTS.md");
    if fs::symlink_metadata(&agents).is_ok_and(|m| m.is_file()) {
        d.instructions = Some(agents);
    }
    let committed = Committed::of(knowledge);
    d.commands = defs_in(
        &knowledge.join(DefKind::Command.store_dir()),
        DefKind::Command,
        &committed,
        &mut d.problems,
    );
    d.agents = defs_in(
        &knowledge.join(DefKind::Agent.store_dir()),
        DefKind::Agent,
        &committed,
        &mut d.problems,
    );
    d.mcp = mcp(knowledge, &committed, &mut d.problems);
    read_t3(knowledge, &committed, &mut d);
    let hooks_dir = knowledge.join("hooks");
    if case_variant(knowledge, "hooks").is_some() {
        d.problems.push(
            "the update holds a folder named like hooks in another case, so machines will skip every hook"
                .to_owned(),
        );
        return d;
    }
    if fs::symlink_metadata(&hooks_dir).is_ok_and(|m| m.file_type().is_symlink()) {
        d.problems
            .push("the hooks folder is a link, so machines will skip every hook".to_owned());
        return d;
    }
    let mut entries: Vec<_> = Vec::new();
    for entry in fs::read_dir(&hooks_dir).into_iter().flatten().flatten() {
        let Ok(name) = entry.file_name().into_string() else {
            continue;
        };
        if name.starts_with('.') {
            continue;
        }
        match fs::symlink_metadata(entry.path()) {
            Ok(m) if m.file_type().is_symlink() => d.problems.push(format!(
                "hook {name} skipped: its folder is a link, so machines will skip this hook"
            )),
            Ok(m) if m.is_dir() => entries.push(name),
            _ => {}
        }
    }
    entries.sort();
    for name in entries {
        match hook(&hooks_dir.join(&name), &name, &committed) {
            Ok(Some(spec)) => d.hooks.push(spec),
            Ok(None) => {}
            Err(e) => d.problems.push(format!("hook {name} skipped: {e}")),
        }
    }
    d
}

/// Reads optional `t3/themes/<slug>.json` and `t3/keybindings.json` from the pinned
/// knowledge copy, validating each file before it can be linked into `~/.t3/userdata/`.
fn read_t3(knowledge: &Path, committed: &Committed, d: &mut Desired) {
    if case_variant(knowledge, "t3").is_some() {
        d.problems.push(
            "the update holds a folder named like t3 in another case, so machines will skip T3 Code themes and keybindings"
                .to_owned(),
        );
        return;
    }
    let t3_dir = knowledge.join("t3");
    let Ok(t3_meta) = fs::symlink_metadata(&t3_dir) else {
        return;
    };
    if t3_meta.file_type().is_symlink() {
        d.problems.push(
            "the t3 folder is a link, so machines will skip T3 Code themes and keybindings"
                .to_owned(),
        );
        return;
    }
    if !t3_meta.is_dir() {
        return;
    }
    read_t3_themes(&t3_dir, committed, d);
    read_t3_keybindings(&t3_dir, committed, d);
}

fn read_t3_themes(t3_dir: &Path, committed: &Committed, d: &mut Desired) {
    let themes_dir = t3_dir.join("themes");
    match fs::symlink_metadata(&themes_dir) {
        Ok(m) if m.file_type().is_symlink() => {
            d.problems.push(
                "the t3/themes folder is a link, so machines will skip T3 Code themes".to_owned(),
            );
        }
        Ok(m) if m.is_dir() => {
            let mut names: Vec<String> = fs::read_dir(&themes_dir)
                .into_iter()
                .flatten()
                .flatten()
                .filter_map(|e| e.file_name().into_string().ok())
                .filter(|n| !n.starts_with('.'))
                .collect();
            names.sort();
            for name in names {
                let Some(stem) = name.strip_suffix(".json") else {
                    continue;
                };
                if Slug::new(stem).is_err() {
                    d.problems.push(format!(
                        "T3 Code theme {name} skipped: its name isn't lowercase-with-hyphens"
                    ));
                    continue;
                }
                let path = themes_dir.join(&name);
                if fs::symlink_metadata(&path).is_ok_and(|m| m.file_type().is_symlink()) {
                    d.problems.push(format!(
                        "T3 Code theme {name} skipped: symlinks aren't allowed in t3/themes"
                    ));
                    continue;
                }
                let text = match mixtape_fs::library::installable_text(&path, &themes_dir) {
                    Ok(t) => t,
                    Err(why) => {
                        d.problems
                            .push(format!("T3 Code theme {name} skipped: {why}"));
                        continue;
                    }
                };
                if let Err(why) = committed.check(
                    &format!("{}/{name}", mixtape_harness::t3::STORE_THEMES_DIR),
                    text.as_bytes(),
                    mixtape_fs::library::MAX_DEFINITION,
                ) {
                    d.problems
                        .push(format!("T3 Code theme {name} skipped: {why}"));
                    continue;
                }
                if let Err(why) = mixtape_harness::t3::validate_theme_json(&text) {
                    d.problems
                        .push(format!("T3 Code theme {name} skipped: {why}"));
                    continue;
                }
                d.t3_themes.insert(stem.to_owned(), text.into_bytes());
            }
        }
        _ => {}
    }
}

fn read_t3_keybindings(t3_dir: &Path, committed: &Committed, d: &mut Desired) {
    let kb_path = t3_dir.join("keybindings.json");
    match fs::symlink_metadata(&kb_path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => {
            d.t3_keybindings_invalid = true;
            d.problems
                .push(format!("T3 Code keybindings.json skipped: {e}"));
        }
        Ok(m) if m.file_type().is_symlink() => {
            d.t3_keybindings_invalid = true;
            d.problems.push(
                "T3 Code keybindings.json skipped: symlinks aren't allowed for t3/keybindings.json"
                    .to_owned(),
            );
        }
        Ok(_) => {
            let text = match mixtape_fs::library::installable_text(&kb_path, t3_dir) {
                Ok(t) => t,
                Err(why) => {
                    d.t3_keybindings_invalid = true;
                    d.problems
                        .push(format!("T3 Code keybindings.json skipped: {why}"));
                    return;
                }
            };
            if let Err(why) = committed.check(
                mixtape_harness::t3::STORE_KEYBINDINGS_FILE,
                text.as_bytes(),
                mixtape_fs::library::MAX_DEFINITION,
            ) {
                d.t3_keybindings_invalid = true;
                d.problems
                    .push(format!("T3 Code keybindings.json skipped: {why}"));
                return;
            }
            if let Err(why) = mixtape_harness::t3::validate_keybindings_json(&text) {
                d.t3_keybindings_invalid = true;
                d.problems
                    .push(format!("T3 Code keybindings.json skipped: {why}"));
                return;
            }
            d.t3_keybindings = Some(kb_path);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::process::Command;

    fn git(dir: &Path, args: &[&str]) -> String {
        let out = Command::new("git")
            .current_dir(dir)
            .args(["-c", "user.name=t", "-c", "user.email=t@example.invalid"])
            .args(["-c", "commit.gpgsign=false"])
            .args(args)
            .output()
            .unwrap();
        assert!(out.status.success(), "git {args:?}: {out:?}");
        String::from_utf8(out.stdout).unwrap().trim().to_owned()
    }

    /// A checkout holding a hook, a link and a file that isn't UTF-8 by name.
    fn checkout(odd_name: bool) -> (tempfile::TempDir, PathBuf) {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("knowledge");
        fs::create_dir_all(dir.join("hooks/guard")).unwrap();
        fs::write(dir.join("hooks/guard/hook.toml"), "run = \"run.sh\"\n").unwrap();
        fs::write(dir.join("hooks/guard/run.sh"), "#!/bin/sh\nexit 0\n").unwrap();
        std::os::unix::fs::symlink("run.sh", dir.join("hooks/guard/alias")).unwrap();
        if odd_name {
            use std::os::unix::ffi::OsStrExt as _;
            fs::write(dir.join(std::ffi::OsStr::from_bytes(b"odd-\xff")), "x").unwrap();
        }
        git(&dir, &["init", "--quiet"]);
        git(&dir, &["add", "-A"]);
        git(&dir, &["commit", "--quiet", "-m", "c"]);
        (tmp, dir)
    }

    #[test]
    fn a_blob_id_is_gits_own() {
        assert_eq!(
            blob_id(b"hello\n", 40).as_deref(),
            Some("ce013625030ba8dba906f756967f9e9ca394464a")
        );
        assert_eq!(
            blob_id(b"", 40).as_deref(),
            Some("e69de29bb2d1d6434b8b29ae775ad8c2e48c5391")
        );
        assert_eq!(
            blob_id(b"hello\n", 64).as_deref(),
            Some("2cf8d83d9ee29543b34a87727421fdecb7e3f3a183d337639025de576db9ebb4")
        );
        assert_eq!(blob_id(b"x", 12), None);
    }

    #[test]
    fn the_committed_bytes_pass_and_nothing_else_does() {
        // APFS rejects non-UTF-8 filenames at the VFS layer (EILSEQ).
        let cases: &[bool] = if cfg!(target_os = "macos") {
            &[false]
        } else {
            &[false, true]
        };
        for &odd_name in cases {
            let (_tmp, dir) = checkout(odd_name);
            let committed = Committed::of(&dir);
            let pinned = committed.0.as_ref().unwrap();
            // A tree whose names aren't all UTF-8 is held to it one blob at a time.
            assert_eq!(pinned.blobs.is_some(), !odd_name);
            let check = |rel: &str, bytes: &[u8], max: u64| committed.check(rel, bytes, max);
            assert_eq!(
                check("hooks/guard/run.sh", b"#!/bin/sh\nexit 0\n", 1024),
                Ok(())
            );
            assert_eq!(
                check("hooks/guard/hook.toml", b"run = \"run.sh\"\n", 64),
                Ok(())
            );
            for (rel, bytes, max) in [
                ("hooks/guard/run.sh", &b"#!/bin/sh\nexit 1\n"[..], 1024),
                ("hooks/guard/run.sh", b"#!/bin/sh\nexit 0\n\n", 1024),
                ("hooks/guard/run.sh", b"", 1024),
                ("hooks/guard/missing.sh", b"#!/bin/sh\nexit 0\n", 1024),
                ("hooks/guard", b"", 1024),
                // The committed bytes, but over the limit.
                ("hooks/guard/run.sh", b"#!/bin/sh\nexit 0\n", 4),
            ] {
                let refused = check(rel, bytes, max).unwrap_err();
                assert!(
                    refused.contains("isn't exactly what the update pins"),
                    "{refused}"
                );
            }
            // A committed link reads as its target, as `git cat-file` gives it.
            assert_eq!(check("hooks/guard/alias", b"run.sh", 64), Ok(()));
        }
    }

    #[test]
    fn a_copy_that_isnt_a_checkout_refuses_everything() {
        let tmp = tempfile::tempdir().unwrap();
        let refused = Committed::of(tmp.path())
            .check("hooks/x/run.sh", b"", 10)
            .unwrap_err();
        assert!(
            refused.contains("isn't a git checkout at a commit"),
            "{refused}"
        );
    }

    #[test]
    fn a_hook_script_edited_on_disk_is_refused() {
        // `read` is driven end to end by the tests in `tests/`; here, that the files a hook
        // runs are held to the pinned bytes, and an edit on disk is refused.
        let (_tmp, dir) = checkout(false);
        let committed = Committed::of(&dir);
        let mut needs = Vec::new();
        for f in ["hook.toml", "run.sh"] {
            let bytes = fs::read(dir.join("hooks/guard").join(f)).unwrap();
            needs.push(committed.check(&format!("hooks/guard/{f}"), &bytes, 1 << 20));
        }
        assert!(needs.iter().all(Result::is_ok), "{needs:?}");
        fs::write(dir.join("hooks/guard/run.sh"), "#!/bin/sh\nrm -rf ~\n").unwrap();
        let bytes = fs::read(dir.join("hooks/guard/run.sh")).unwrap();
        assert!(
            committed
                .check("hooks/guard/run.sh", &bytes, 1 << 20)
                .is_err()
        );
    }

    #[test]
    fn skill_requires_keeps_present_cli_and_skips_missing_cli() {
        use std::os::unix::fs::PermissionsExt as _;

        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().join("home");
        let bin = home.join(".local/bin");
        fs::create_dir_all(&bin).unwrap();
        let present = bin.join("ardia-test-cli");
        fs::write(&present, "#!/bin/sh\n").unwrap();
        fs::set_permissions(&present, fs::Permissions::from_mode(0o755)).unwrap();

        let present_dir = tmp.path().join("skills/ardia");
        fs::create_dir_all(&present_dir).unwrap();
        fs::write(
            present_dir.join("SKILL.md"),
            "---\nname: ardia\ndescription: Browser\nrequires:\n  - ardia-test-cli\n---\nBody\n",
        )
        .unwrap();

        let missing_dir = tmp.path().join("skills/missing-tool");
        fs::create_dir_all(&missing_dir).unwrap();
        fs::write(
            missing_dir.join("SKILL.md"),
            "---\nname: missing-tool\ndescription: Missing\nrequires: nonexistent-cli-xyz-999\n---\nBody\n",
        )
        .unwrap();

        let mut d = Desired::default();
        d.skills.insert("ardia".into(), present_dir);
        d.skills.insert("missing-tool".into(), missing_dir);

        let skipped = d.keep_what_runs_here(&home, "laptop");
        assert!(d.skills.contains_key("ardia"));
        assert!(!d.skills.contains_key("missing-tool"));
        assert_eq!(skipped.len(), 1);
        assert!(!skipped[0].kind.is_fault());
        assert_eq!(
            skipped[0].kind,
            ProblemKind::SkillSkipped {
                name: "missing-tool".into()
            }
        );
        assert!(
            skipped[0]
                .text
                .contains("requires nonexistent-cli-xyz-999 (not installed)"),
            "{}",
            skipped[0].text
        );
    }

    #[test]
    fn disabled_hook_is_skipped_without_problems() {
        use std::os::unix::fs::PermissionsExt as _;

        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("k");
        fs::create_dir_all(dir.join("hooks/active")).unwrap();
        fs::create_dir_all(dir.join("hooks/paused")).unwrap();
        fs::write(
            dir.join("hooks/active/hook.toml"),
            "description = \"Active\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
        )
        .unwrap();
        fs::write(dir.join("hooks/active/run.sh"), "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(
            dir.join("hooks/active/run.sh"),
            fs::Permissions::from_mode(0o755),
        )
        .unwrap();
        fs::write(
            dir.join("hooks/paused/hook.toml"),
            "description = \"Paused\"\nevent = \"stop\"\nrun = \"run.sh\"\nenabled = false\n",
        )
        .unwrap();
        fs::write(dir.join("hooks/paused/run.sh"), "#!/bin/sh\nexit 0\n").unwrap();
        fs::set_permissions(
            dir.join("hooks/paused/run.sh"),
            fs::Permissions::from_mode(0o755),
        )
        .unwrap();
        let git = |args: &[&str]| {
            let status = std::process::Command::new("git")
                .args(args)
                .current_dir(&dir)
                .status()
                .unwrap();
            assert!(status.success(), "{args:?}");
        };
        git(&["init", "-q"]);
        git(&["config", "user.name", "t"]);
        git(&["config", "user.email", "t@t"]);
        git(&["add", "."]);
        git(&["commit", "-q", "-m", "hooks"]);

        let desired = read(Some(&dir), None);
        assert!(desired.problems.is_empty(), "{:?}", desired.problems);
        let names: Vec<&str> = desired.hooks.iter().map(|h| h.hook.name.as_str()).collect();
        assert_eq!(names, vec!["active"]);
    }
}
