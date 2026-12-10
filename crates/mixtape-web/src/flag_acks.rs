//! Owner-only, SHA-256-pinned dismissals for false-positive content scanner flags.
//!
//! Security invariants:
//! - Dismissals are persisted in `<state_dir>/flag-acks.json` (never in git), mode `0600`,
//!   written atomically via [`mixtape_fs::atomic::write_private`], refusing symlinks on both
//!   read and write.
//! - Only an authenticated hub owner (`POST /flags/dismiss`, `POST /flags/restore` guarded by
//!   [`crate::change::Owner`] passkey session + CSRF + same-origin check) can dismiss or
//!   restore an alert. No MCP tool or unauthenticated endpoint can ever dismiss flags.
//! - Every dismissal pins a deterministic SHA-256 digest computed over all scanned files of
//!   the item (sorted by relative path, length-prefixed path and bytes). Editing any file in
//!   the item changes the digest and automatically re-surfaces the scanner alert.
//! - Corrupt, oversized, or symlinked state files fail closed (zero active dismissals).

use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;
use std::fs;
use std::io::Read as _;
use std::path::{Component, Path, PathBuf};
use std::sync::Mutex;

use axum::extract::{Form, State};
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::catalog::{Catalog, HookManifest, MemoryPage, SkillHome};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_fs::Sources;
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::auth::safe_next;
use crate::change::{Owner, csrf_field};
use crate::{AppError, AppState};

/// File name under `<state_dir>` holding SHA-256-pinned scanner flag dismissals.
pub(crate) const ACKS_FILE: &str = "flag-acks.json";

/// Schema version of `<state_dir>/flag-acks.json`.
const SCHEMA_VERSION: u32 = 1;

/// Maximum on-disk size of `flag-acks.json` accepted on load and enforced on save
/// (`1 MiB` comfortably holds `MAX_ACKS` maximum-length entries formatted as pretty JSON).
const MAX_ACKS_FILE_BYTES: u64 = 1024 * 1024;

/// Maximum `hook.toml` size parsed when locating `manifest.run` for hook content digests.
const MAX_HOOK_MANIFEST_BYTES: u64 = 256 * 1024;

/// Maximum number of dismissed items kept in `flag-acks.json`.
const MAX_ACKS: usize = 2000;

/// Maximum key length accepted in `flag-acks.json` or form submissions.
const MAX_KEY_BYTES: usize = 256;

/// Domain separation prefix for item content SHA-256 digests.
const DIGEST_DOMAIN: &[u8] = b"mixtape:flag-ack:v1\0";

/// Maximum total bytes hashed for a single catalog item (bounds I/O).
const MAX_ITEM_HASH_BYTES: u64 = 64 * 1024 * 1024;

/// Maximum number of files hashed for a single catalog item (matches catalog walk budget).
const MAX_ITEM_HASH_FILES: usize = 256;

/// Maximum directory depth when walking a skill or hook directory (matches catalog `MAX_DEPTH`).
const MAX_WALK_DEPTH: usize = 4;

/// On-disk schema of `<state_dir>/flag-acks.json`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct AckFile {
    version: u32,
    entries: BTreeMap<String, AckEntry>,
}

/// One dismissed item entry, pinned to the exact SHA-256 of its scanned content.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AckEntry {
    /// Lowercase 64-character hex SHA-256 digest of the item's scanned files.
    pub sha256: String,
    /// Unix timestamp (seconds) when the owner dismissed the alert.
    pub at: u64,
}

/// Canonical identifier for a catalog item whose content scanner flags can be dismissed.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum AckTarget {
    Skill {
        home: SkillHome,
        name: Slug,
    },
    Instruction {
        scope: Scope,
        file_name: String,
    },
    Memory {
        scope: Scope,
        claude_local: bool,
        file: String,
    },
    Hook {
        scope: Scope,
        name: Slug,
    },
}

impl AckTarget {
    /// Canonical string key persisted in `flag-acks.json` and carried by Hub forms.
    #[must_use]
    pub fn key(&self) -> String {
        match self {
            Self::Skill { home, name } => format!("skill:{}/{name}", home.key()),
            Self::Instruction { scope, file_name } => {
                format!("instruction:{}/{file_name}", scope_key(scope))
            }
            Self::Memory {
                scope,
                claude_local,
                file,
            } => {
                if *claude_local {
                    format!("memory:{}:claude/{file}", scope_key(scope))
                } else {
                    format!("memory:{}/{file}", scope_key(scope))
                }
            }
            Self::Hook { scope, name } => format!("hook:{}/{name}", scope_key(scope)),
        }
    }

    /// Parses and validates a canonical key. Returns `None` for malformed or unsafe keys.
    #[must_use]
    pub fn parse(raw: &str) -> Option<Self> {
        if raw.is_empty() || raw.len() > MAX_KEY_BYTES || raw.bytes().any(|b| b < 0x20 || b == 0x7f)
        {
            return None;
        }
        let (kind, rest) = raw.split_once(':')?;
        match kind {
            "skill" => {
                let (home_str, name_str) = rest.split_once('/')?;
                if name_str.contains('/') {
                    return None;
                }
                let home = parse_skill_home(home_str)?;
                let name = Slug::new(name_str.to_owned()).ok()?;
                Some(Self::Skill { home, name })
            }
            "instruction" => {
                let (scope_str, file_name) = rest.split_once('/')?;
                if !matches!(file_name, "AGENTS.md" | "CLAUDE.md") {
                    return None;
                }
                let scope = parse_scope(scope_str)?;
                if scope == Scope::Global && file_name != "AGENTS.md" {
                    return None;
                }
                Some(Self::Instruction {
                    scope,
                    file_name: file_name.to_owned(),
                })
            }
            "memory" => {
                let (scope_part, file) = rest.split_once('/')?;
                let (scope, claude_local) = if let Some(proj) = scope_part.strip_suffix(":claude") {
                    let slug = Slug::new(proj.to_owned()).ok()?;
                    (Scope::Project(slug), true)
                } else {
                    (parse_scope(scope_part)?, false)
                };
                if !valid_memory_rel(&scope, claude_local, file) {
                    return None;
                }
                Some(Self::Memory {
                    scope,
                    claude_local,
                    file: file.to_owned(),
                })
            }
            "hook" => {
                let (scope_str, name_str) = rest.split_once('/')?;
                if name_str.contains('/') {
                    return None;
                }
                let scope = parse_scope(scope_str)?;
                let name = Slug::new(name_str.to_owned()).ok()?;
                Some(Self::Hook { scope, name })
            }
            _ => None,
        }
    }

    /// Fallback Hub path for this target when no valid `back` URL was supplied.
    #[must_use]
    pub fn default_href(&self) -> String {
        match self {
            Self::Skill { home, name } => format!("/skills/{}/{name}", home.key()),
            Self::Instruction { scope, file_name } => {
                format!("/instructions/{}/{file_name}", scope_key(scope))
            }
            Self::Memory { scope, .. } => match scope {
                Scope::Global => "/memory".to_owned(),
                Scope::Project(p) => format!("/memory?scope={p}"),
            },
            Self::Hook { scope, name } => {
                let sk = scope_key(scope);
                format!("/hooks?open={sk}/{name}#hook-{sk}-{name}")
            }
        }
    }
}

fn scope_key(scope: &Scope) -> &str {
    match scope {
        Scope::Global => "global",
        Scope::Project(p) => p.as_str(),
    }
}

fn parse_scope(s: &str) -> Option<Scope> {
    if s == "global" {
        Some(Scope::Global)
    } else {
        Slug::new(s.to_owned()).ok().map(Scope::Project)
    }
}

fn parse_skill_home(s: &str) -> Option<SkillHome> {
    match s {
        "private" => Some(SkillHome::Private),
        "public" => Some(SkillHome::Public),
        other => Slug::new(other.to_owned()).ok().map(SkillHome::Project),
    }
}

fn valid_rel_path(rel: &str) -> bool {
    if rel.is_empty()
        || rel.len() > 200
        || rel.starts_with('/')
        || rel.ends_with('/')
        || rel.contains('\\')
        || rel.contains("//")
        || rel.bytes().any(|b| b < 0x20 || b == 0x7f)
    {
        return false;
    }
    let path = Path::new(rel);
    let mut parts = 0usize;
    for comp in path.components() {
        match comp {
            Component::Normal(seg) => {
                let Some(s) = seg.to_str() else {
                    return false;
                };
                if s.is_empty() || s.starts_with('.') {
                    return false;
                }
                parts += 1;
            }
            _ => return false,
        }
    }
    parts > 0
}

fn valid_memory_rel(scope: &Scope, claude_local: bool, file: &str) -> bool {
    if !valid_rel_path(file) || file.strip_suffix(".md").is_none() {
        return false;
    }
    if claude_local {
        return matches!(scope, Scope::Project(_));
    }
    match scope {
        Scope::Global => file.starts_with("memory/"),
        Scope::Project(p) => file.starts_with(&format!("memory/projects/{p}/")),
    }
}

#[must_use]
pub(crate) fn skill_key(home: &SkillHome, name: &Slug) -> String {
    AckTarget::Skill {
        home: home.clone(),
        name: name.clone(),
    }
    .key()
}

#[must_use]
pub(crate) fn instruction_key(scope: &Scope, file_name: &str) -> String {
    format!("instruction:{}/{file_name}", scope_key(scope))
}

#[must_use]
pub(crate) fn memory_key(page: &MemoryPage) -> String {
    AckTarget::Memory {
        scope: page.scope.clone(),
        claude_local: page.kept_by == Some(HarnessKind::ClaudeCode),
        file: page.file.clone(),
    }
    .key()
}

#[must_use]
pub(crate) fn hook_key(scope: &Scope, name: &Slug) -> String {
    AckTarget::Hook {
        scope: scope.clone(),
        name: name.clone(),
    }
    .key()
}

fn is_valid_sha256(s: &str) -> bool {
    s.len() == 64
        && s.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn hex_lower(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        let _ = write!(&mut out, "{b:02x}");
    }
    out
}

// ---------------------------------------------------------------- SHA-256 content digest

fn project_root<'a>(sources: &'a Sources, project: &Slug) -> Option<&'a Path> {
    sources
        .projects
        .iter()
        .find(|p| &p.name == project)
        .map(|p| p.root.as_path())
}

/// Checks that `path` is either a regular file or a symlink whose canonical target stays
/// strictly inside `root` without passing through any hidden component (matching
/// `mixtape_fs::catalog`'s symlink rules).
fn resolve_readable_file(root: &Path, path: &Path, allow_symlink: bool) -> Option<PathBuf> {
    let lmeta = fs::symlink_metadata(path).ok()?;
    if lmeta.file_type().is_symlink() {
        if !allow_symlink {
            return None;
        }
        let canon_root = fs::canonicalize(root).ok()?;
        let canon_file = fs::canonicalize(path).ok()?;
        let rel = canon_file.strip_prefix(&canon_root).ok()?;
        for comp in rel.components() {
            match comp {
                Component::Normal(seg) if !seg.to_string_lossy().starts_with('.') => {}
                _ => return None,
            }
        }
        if !fs::metadata(&canon_file).ok()?.is_file() {
            return None;
        }
        Some(canon_file)
    } else if lmeta.is_file() {
        Some(path.to_path_buf())
    } else {
        None
    }
}

/// Walks regular, non-hidden files under `dir` (never following symlinks), returning paths
/// relative to `dir` paired with their full paths, sorted by relative path. Returns `None`
/// if the directory has more than [`MAX_ITEM_HASH_FILES`] files or cannot be read.
fn walk_regular_files(
    dir: &Path,
    prefix: &str,
    depth: usize,
    out: &mut Vec<(String, PathBuf)>,
) -> Option<()> {
    let mut entries = Vec::new();
    for entry in fs::read_dir(dir).ok()? {
        let entry = entry.ok()?;
        let name = entry.file_name().into_string().ok()?;
        if name.starts_with('.') {
            continue;
        }
        entries.push((name, entry.path()));
    }
    entries.sort_by(|a, b| a.0.cmp(&b.0));

    for (name, path) in entries {
        let meta = fs::symlink_metadata(&path).ok()?;
        let ft = meta.file_type();
        let rel = if prefix.is_empty() {
            name
        } else {
            format!("{prefix}/{name}")
        };
        if ft.is_symlink() {
            continue;
        }
        if ft.is_file() {
            if out.len() >= MAX_ITEM_HASH_FILES {
                return None;
            }
            out.push((rel, path));
        } else if ft.is_dir() && depth + 1 < MAX_WALK_DEPTH {
            walk_regular_files(&path, &rel, depth + 1, out)?;
        }
    }
    Some(())
}

/// Streams a sorted list of `(rel_path, disk_path)` files into a length-prefixed SHA-256
/// digest bound to `key`. Returns `None` if any file disappears, mutates in size mid-read,
/// or exceeds [`MAX_ITEM_HASH_BYTES`].
fn hash_files(key: &str, files: &[(String, PathBuf)]) -> Option<String> {
    let mut hasher = Sha256::new();
    hasher.update(DIGEST_DOMAIN);
    hasher.update((key.len() as u64).to_be_bytes());
    hasher.update(key.as_bytes());
    hasher.update((files.len() as u64).to_be_bytes());

    let mut total: u64 = 0;
    let mut buf = [0u8; 8192];
    for (rel, path) in files {
        let meta = fs::metadata(path).ok()?;
        if !meta.is_file() {
            return None;
        }
        let expected_len = meta.len();
        total = total.checked_add(expected_len)?;
        if total > MAX_ITEM_HASH_BYTES {
            return None;
        }
        hasher.update((rel.len() as u64).to_be_bytes());
        hasher.update(rel.as_bytes());
        hasher.update(expected_len.to_be_bytes());

        let mut file = fs::File::open(path).ok()?;
        let mut bytes_read: u64 = 0;
        loop {
            let n = file.read(&mut buf).ok()?;
            if n == 0 {
                break;
            }
            bytes_read = bytes_read.checked_add(n as u64)?;
            if bytes_read > expected_len {
                return None;
            }
            hasher.update(&buf[..n]);
        }
        if bytes_read != expected_len {
            return None;
        }
    }
    Some(hex_lower(&hasher.finalize()))
}

/// Computes the deterministic SHA-256 digest of all scanned files belonging to `target`.
///
/// Any edit, addition, deletion, or rename of any scanned file in the item produces a
/// different digest, invalidating any stored dismissal.
#[must_use]
pub(crate) fn digest_target(sources: &Sources, target: &AckTarget) -> Option<String> {
    let key = target.key();
    match target {
        AckTarget::Skill { home, name } => {
            let (repo_root, dir) = match home {
                SkillHome::Private => (
                    sources.knowledge.as_path(),
                    sources.knowledge.join("skills").join(name.as_str()),
                ),
                SkillHome::Public => {
                    let pub_root = sources.public_skills.as_deref()?;
                    (pub_root, pub_root.join(name.as_str()))
                }
                SkillHome::Project(p) => {
                    let proj = project_root(sources, p)?;
                    (proj, proj.join(".agents/skills").join(name.as_str()))
                }
            };
            let dmeta = fs::symlink_metadata(&dir).ok()?;
            if dmeta.file_type().is_symlink() || !dmeta.is_dir() {
                return None;
            }
            let skill_md = resolve_readable_file(repo_root, &dir.join("SKILL.md"), true)?;
            let mut files = Vec::new();
            walk_regular_files(&dir, "", 0, &mut files)?;
            files.retain(|(rel, _)| rel != "SKILL.md");
            files.push(("SKILL.md".to_owned(), skill_md));
            files.sort_by(|a, b| a.0.cmp(&b.0));
            hash_files(&key, &files)
        }
        AckTarget::Instruction { scope, file_name } => {
            let root = match scope {
                Scope::Global => sources.knowledge.as_path(),
                Scope::Project(p) => project_root(sources, p)?,
            };
            let resolved = resolve_readable_file(root, &root.join(file_name), true)?;
            hash_files(&key, &[(file_name.clone(), resolved)])
        }
        AckTarget::Memory {
            scope,
            claude_local,
            file,
        } => {
            let root: PathBuf = if *claude_local {
                let Scope::Project(p) = scope else {
                    return None;
                };
                let proj = project_root(sources, p)?;
                mixtape_harness::claude_project_memory(&sources.home, proj)
            } else {
                sources.knowledge.clone()
            };
            let resolved = resolve_readable_file(&root, &root.join(file), true)?;
            hash_files(&key, &[(file.clone(), resolved)])
        }
        AckTarget::Hook { scope, name } => digest_hook(sources, scope, name, &key),
    }
}

fn digest_hook(sources: &Sources, scope: &Scope, name: &Slug, key: &str) -> Option<String> {
    let (repo_root, dir) = match scope {
        Scope::Global => (
            sources.knowledge.as_path(),
            sources.knowledge.join("hooks").join(name.as_str()),
        ),
        Scope::Project(p) => {
            let root = project_root(sources, p)?;
            (root, root.join(".agents/hooks").join(name.as_str()))
        }
    };
    let dmeta = fs::symlink_metadata(&dir).ok()?;
    if dmeta.file_type().is_symlink() || !dmeta.is_dir() {
        return None;
    }
    // Match `mixtape_fs::catalog::Reader::load_hooks`: `hook.toml` may be an in-repo
    // symlink, and `manifest.run` (when a plain filename) may be a symlink resolving
    // inside the hook folder to any depth. Pin both explicitly so retargeting or
    // editing a deep symlink target always invalidates the SHA-256 dismissal.
    let hook_toml = resolve_readable_file(repo_root, &dir.join("hook.toml"), true)?;
    let mut files = Vec::new();
    walk_regular_files(&dir, "", 0, &mut files)?;
    files.retain(|(rel, _)| rel != "hook.toml");
    files.push(("hook.toml".to_owned(), hook_toml.clone()));

    let mut manifest_bytes = Vec::new();
    let read = fs::File::open(&hook_toml)
        .ok()?
        .take(MAX_HOOK_MANIFEST_BYTES + 1)
        .read_to_end(&mut manifest_bytes)
        .ok()?;
    if read as u64 > MAX_HOOK_MANIFEST_BYTES {
        return None;
    }
    let manifest_text = std::str::from_utf8(&manifest_bytes).ok()?;
    if let Ok(manifest) = toml::from_str::<HookManifest>(manifest_text) {
        let run = &manifest.run;
        let plain_name = !run.is_empty() && !run.contains(['/', '\\']) && !run.starts_with('.');
        if plain_name && run != "hook.toml" {
            let run_path = dir.join(run);
            if fs::symlink_metadata(&run_path).is_ok() {
                // Fail closed if the referenced script symlink escapes the hook folder
                // or is unreadable.
                let resolved_run = resolve_readable_file(&dir, &run_path, true)?;
                files.retain(|(rel, _)| rel != run);
                files.push((run.clone(), resolved_run));
            }
        }
    }
    files.sort_by(|a, b| a.0.cmp(&b.0));
    hash_files(key, &files)
}

/// Evaluates which currently flagged items in `catalog` have a matching SHA-256 dismissal
/// in `acks`. Clean items and items without a stored entry are skipped without disk reads.
#[must_use]
pub(crate) fn active_dismissals(
    sources: &Sources,
    catalog: &Catalog,
    acks: &FlagAcks,
) -> BTreeSet<String> {
    let stored = acks.snapshot();
    if stored.is_empty() {
        return BTreeSet::new();
    }
    let mut dismissed = BTreeSet::new();
    let mut check = |target: AckTarget| {
        let key = target.key();
        let Some(expected) = stored.get(&key) else {
            return;
        };
        if digest_target(sources, &target).as_deref() == Some(expected.as_str()) {
            dismissed.insert(key);
        }
    };

    for s in catalog.skills.iter().filter(|s| !s.flags.is_empty()) {
        check(AckTarget::Skill {
            home: s.home.clone(),
            name: s.name.clone(),
        });
    }
    for f in catalog.instructions.iter().filter(|f| !f.flags.is_empty()) {
        check(AckTarget::Instruction {
            scope: f.scope.clone(),
            file_name: f.file_name.clone(),
        });
    }
    for m in catalog.memory.iter().filter(|m| !m.flags.is_empty()) {
        check(AckTarget::Memory {
            scope: m.scope.clone(),
            claude_local: m.kept_by == Some(HarnessKind::ClaudeCode),
            file: m.file.clone(),
        });
    }
    for h in catalog.hooks.iter().filter(|h| !h.flags.is_empty()) {
        check(AckTarget::Hook {
            scope: h.scope.clone(),
            name: h.name.clone(),
        });
    }
    dismissed
}

// ---------------------------------------------------------------- persistent store

/// Owner-only persistent store for SHA-256-pinned scanner flag dismissals
/// (`<state_dir>/flag-acks.json`, mode `0600`).
#[derive(Debug)]
pub struct FlagAcks {
    path: PathBuf,
    entries: Mutex<BTreeMap<String, AckEntry>>,
}

impl FlagAcks {
    /// Opens `<state_dir>/flag-acks.json`. Missing, symlinked, oversized, or corrupt files
    /// fail closed to an empty map without crashing.
    #[must_use]
    pub fn open(state_dir: &Path) -> Self {
        let path = state_dir.join(ACKS_FILE);
        let entries = load_entries(state_dir, &path);
        Self {
            path,
            entries: Mutex::new(entries),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, BTreeMap<String, AckEntry>> {
        self.entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }

    /// Snapshot of currently stored `(key -> sha256)` pairs.
    #[must_use]
    pub fn snapshot(&self) -> BTreeMap<String, String> {
        self.lock()
            .iter()
            .map(|(k, v)| (k.clone(), v.sha256.clone()))
            .collect()
    }

    /// Records a SHA-256-pinned dismissal, persisting atomically (`0600`, symlink-refused)
    /// before updating in-memory state.
    ///
    /// # Errors
    /// Returns an error if the key/digest is invalid, the store limit is exceeded, the
    /// path is a symlink, or writing fails.
    pub fn dismiss(&self, key: String, sha256: String, at: u64) -> Result<(), String> {
        if AckTarget::parse(&key).is_none() {
            return Err("Invalid item key.".to_owned());
        }
        if !is_valid_sha256(&sha256) {
            return Err("Invalid content digest.".to_owned());
        }
        let mut guard = self.lock();
        if !guard.contains_key(&key) && guard.len() >= MAX_ACKS {
            return Err(format!("Dismissal store is full ({MAX_ACKS} items)."));
        }
        let mut candidate = guard.clone();
        candidate.insert(key, AckEntry { sha256, at });
        save_entries(&self.path, &candidate)?;
        *guard = candidate;
        Ok(())
    }

    /// Removes a dismissal for `key` if present, persisting atomically (`0600`,
    /// symlink-refused) before updating in-memory state.
    ///
    /// # Errors
    /// Returns an error if the path is a symlink or writing fails.
    pub fn restore(&self, key: &str) -> Result<bool, String> {
        let mut guard = self.lock();
        if !guard.contains_key(key) {
            return Ok(false);
        }
        let mut candidate = guard.clone();
        candidate.remove(key);
        save_entries(&self.path, &candidate)?;
        *guard = candidate;
        Ok(true)
    }
}

fn load_entries(state_dir: &Path, path: &Path) -> BTreeMap<String, AckEntry> {
    match fs::symlink_metadata(state_dir) {
        Ok(m) if m.file_type().is_symlink() || !m.is_dir() => {
            tracing::warn!(
                "ignoring {}: state directory is a symlink or not a directory",
                path.display()
            );
            return BTreeMap::new();
        }
        Ok(_) => {}
        Err(_) => return BTreeMap::new(),
    }
    let meta = match fs::symlink_metadata(path) {
        Ok(m) => m,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return BTreeMap::new(),
        Err(e) => {
            tracing::warn!("cannot stat {}: {e}", path.display());
            return BTreeMap::new();
        }
    };
    if meta.file_type().is_symlink() || !meta.is_file() {
        tracing::warn!(
            "ignoring {}: must be a regular file, not a symlink",
            path.display()
        );
        return BTreeMap::new();
    }
    if meta.len() > MAX_ACKS_FILE_BYTES {
        tracing::warn!("ignoring {}: file is unexpectedly large", path.display());
        return BTreeMap::new();
    }
    let mut bytes = Vec::new();
    let read =
        fs::File::open(path).and_then(|f| f.take(MAX_ACKS_FILE_BYTES + 1).read_to_end(&mut bytes));
    match read {
        Ok(n) if n as u64 > MAX_ACKS_FILE_BYTES => {
            tracing::warn!("ignoring {}: file exceeded size limit", path.display());
            return BTreeMap::new();
        }
        Ok(_) => {}
        Err(e) => {
            tracing::warn!("cannot read {}: {e}", path.display());
            return BTreeMap::new();
        }
    }
    let parsed: AckFile = match serde_json::from_slice(&bytes) {
        Ok(v) => v,
        Err(e) => {
            tracing::warn!("cannot parse {}: {e}", path.display());
            return BTreeMap::new();
        }
    };
    if parsed.version != SCHEMA_VERSION || parsed.entries.len() > MAX_ACKS {
        tracing::warn!(
            "ignoring {}: unsupported schema version or entry count",
            path.display()
        );
        return BTreeMap::new();
    }
    for (k, v) in &parsed.entries {
        if AckTarget::parse(k).is_none() || !is_valid_sha256(&v.sha256) {
            tracing::warn!(
                "ignoring {}: invalid key or digest entry; failing closed",
                path.display()
            );
            return BTreeMap::new();
        }
    }
    parsed.entries
}

fn save_entries(path: &Path, entries: &BTreeMap<String, AckEntry>) -> Result<(), String> {
    let dir = path
        .parent()
        .ok_or_else(|| "Invalid flag-acks state path.".to_owned())?;
    match fs::symlink_metadata(dir) {
        Ok(m) if m.file_type().is_symlink() || !m.is_dir() => {
            return Err("State folder is a symlink or not a directory.".to_owned());
        }
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("Could not check state folder: {e}")),
    }
    match fs::symlink_metadata(path) {
        Ok(m) if m.file_type().is_symlink() || !m.is_file() => {
            return Err("flag-acks.json is a symlink or not a regular file.".to_owned());
        }
        Ok(_) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("Could not check flag-acks.json: {e}")),
    }
    let file = AckFile {
        version: SCHEMA_VERSION,
        entries: entries.clone(),
    };
    let bytes = serde_json::to_vec_pretty(&file)
        .map_err(|e| format!("Could not encode scanner dismissals: {e}"))?;
    if bytes.len() as u64 > MAX_ACKS_FILE_BYTES {
        return Err("Dismissal store exceeds maximum file size.".to_owned());
    }
    mixtape_fs::atomic::write_private(path, &bytes)
        .map_err(|e| format!("Could not save scanner dismissals: {e}"))
}

// ---------------------------------------------------------------- operations (no axum types)

#[derive(Debug, PartialEq, Eq)]
pub(crate) enum AckError {
    BadKey,
    NotFound,
    Io(String),
}

pub(crate) fn dismiss_item(
    sources: &Sources,
    acks: &FlagAcks,
    raw_key: &str,
    now: u64,
) -> Result<AckTarget, AckError> {
    let target = AckTarget::parse(raw_key).ok_or(AckError::BadKey)?;
    let digest = digest_target(sources, &target).ok_or(AckError::NotFound)?;
    acks.dismiss(target.key(), digest, now)
        .map_err(AckError::Io)?;
    Ok(target)
}

pub(crate) fn restore_item(acks: &FlagAcks, raw_key: &str) -> Result<AckTarget, AckError> {
    let target = AckTarget::parse(raw_key).ok_or(AckError::BadKey)?;
    acks.restore(&target.key()).map_err(AckError::Io)?;
    Ok(target)
}

// ---------------------------------------------------------------- HTTP handlers (owner-only)

#[derive(Deserialize)]
pub(crate) struct FlagAckForm {
    csrf: String,
    key: String,
    #[serde(default)]
    back: String,
}

csrf_field!(FlagAckForm);

fn redirect_target(back: &str, target: &AckTarget) -> String {
    let trimmed = back.trim();
    if trimmed.is_empty() {
        target.default_href()
    } else {
        safe_next(trimmed)
    }
}

/// `POST /flags/dismiss`: owner-only dismissal of an item's current content scanner flags,
/// pinned to the fresh SHA-256 of its scanned files on disk.
pub(crate) async fn dismiss(
    State(s): State<AppState>,
    owner: Owner<Form<FlagAckForm>>,
) -> Response {
    let form = owner.body.0;
    let sources = std::sync::Arc::clone(&s.sources);
    let writer = std::sync::Arc::clone(&owner.w);
    let key = form.key.clone();
    let res = tokio::task::spawn_blocking(move || {
        dismiss_item(&sources, &writer.flag_acks, &key, crate::clients::now())
    })
    .await
    .unwrap_or_else(|_| Err(AckError::Io("Could not dismiss alert.".to_owned())));
    match res {
        Ok(target) => {
            s.invalidate().await;
            Redirect::to(&redirect_target(&form.back, &target)).into_response()
        }
        Err(AckError::BadKey) => {
            AppError::Bad("Invalid scanner alert target.".into()).into_response()
        }
        Err(AckError::NotFound) => AppError::NotFound.into_response(),
        Err(AckError::Io(e)) => {
            tracing::error!("flag dismiss failed: {e}");
            AppError::Internal.into_response()
        }
    }
}

/// `POST /flags/restore`: owner-only restoration of a previously dismissed scanner alert.
pub(crate) async fn restore(
    State(s): State<AppState>,
    owner: Owner<Form<FlagAckForm>>,
) -> Response {
    let form = owner.body.0;
    let writer = std::sync::Arc::clone(&owner.w);
    let key = form.key.clone();
    let res = tokio::task::spawn_blocking(move || restore_item(&writer.flag_acks, &key))
        .await
        .unwrap_or_else(|_| Err(AckError::Io("Could not restore alert.".to_owned())));
    match res {
        Ok(target) => {
            s.invalidate().await;
            Redirect::to(&redirect_target(&form.back, &target)).into_response()
        }
        Err(AckError::BadKey) => {
            AppError::Bad("Invalid scanner alert target.".into()).into_response()
        }
        Err(AckError::NotFound) => AppError::NotFound.into_response(),
        Err(AckError::Io(e)) => {
            tracing::error!("flag restore failed: {e}");
            AppError::Internal.into_response()
        }
    }
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::{PermissionsExt as _, symlink};

    use mixtape_fs::Project;

    use super::*;

    fn test_sources(tmp: &Path) -> Sources {
        let knowledge = tmp.join("knowledge");
        let project = tmp.join("shop");
        fs::create_dir_all(&knowledge).unwrap();
        fs::create_dir_all(&project).unwrap();
        Sources {
            knowledge,
            public_skills: None,
            projects: vec![Project {
                name: Slug::new("shop").unwrap(),
                root: project,
            }],
            home: tmp.join("home"),
        }
    }

    #[test]
    fn key_round_trips_and_rejects_traversal() {
        let valid = [
            "skill:private/cua-driver",
            "skill:public/helper",
            "skill:shop/deploy",
            "instruction:global/AGENTS.md",
            "instruction:shop/CLAUDE.md",
            "memory:global/memory/notes.md",
            "memory:shop/memory/projects/shop/note.md",
            "memory:shop:claude/feedback.md",
            "hook:global/guard",
            "hook:shop/pre-commit",
        ];
        for k in valid {
            let parsed = AckTarget::parse(k).unwrap_or_else(|| panic!("should parse: {k}"));
            assert_eq!(parsed.key(), k);
        }

        let invalid = [
            "",
            "skill:private/../escape",
            "skill:private/bad/extra",
            "instruction:global/CLAUDE.md",
            "instruction:global/../../etc/passwd",
            "memory:global/../../etc/passwd.md",
            "memory:global/other/note.md",
            "memory:global/memory/.hidden.md",
            "memory:global/memory/not-md.txt",
            "memory:shop/memory/projects/other/note.md",
            "hook:global/bad/sub",
            "unknown:global/foo",
        ];
        for k in invalid {
            assert!(AckTarget::parse(k).is_none(), "must reject: {k}");
        }
    }

    #[test]
    fn digest_changes_on_any_file_edit_addition_or_rename() {
        let tmp = tempfile::tempdir().unwrap();
        let sources = test_sources(tmp.path());
        let skill_dir = sources.knowledge.join("skills/cua-driver");
        fs::create_dir_all(&skill_dir).unwrap();
        fs::write(
            skill_dir.join("SKILL.md"),
            "---\nname: cua-driver\n---\nSafe.\n",
        )
        .unwrap();
        fs::write(
            skill_dir.join("RUNTIME.md"),
            "{\"element_token\":\"s0000002a:14\"}\n",
        )
        .unwrap();

        let target = AckTarget::parse("skill:private/cua-driver").unwrap();
        let d1 = digest_target(&sources, &target).unwrap();
        assert!(is_valid_sha256(&d1));
        assert_eq!(digest_target(&sources, &target).unwrap(), d1);

        // Editing a supporting file changes the digest.
        fs::write(
            skill_dir.join("RUNTIME.md"),
            "{\"element_token\":\"s0000002a:15\"}\n",
        )
        .unwrap();
        let d2 = digest_target(&sources, &target).unwrap();
        assert_ne!(d1, d2);

        // Adding another file changes the digest.
        fs::write(skill_dir.join("extra.md"), "extra\n").unwrap();
        let d3 = digest_target(&sources, &target).unwrap();
        assert_ne!(d2, d3);

        // Renaming a file changes the digest even with identical content.
        fs::rename(skill_dir.join("extra.md"), skill_dir.join("other.md")).unwrap();
        let d4 = digest_target(&sources, &target).unwrap();
        assert_ne!(d3, d4);
    }

    #[test]
    fn store_writes_0600_and_fails_closed_on_corrupt_oversized_or_symlink() {
        let tmp = tempfile::tempdir().unwrap();
        let state_dir = tmp.path().join("state");
        fs::create_dir_all(&state_dir).unwrap();

        let acks = FlagAcks::open(&state_dir);
        let digest = "a".repeat(64);
        acks.dismiss("skill:private/demo".into(), digest.clone(), 1234)
            .unwrap();

        let path = state_dir.join(ACKS_FILE);
        let mode = fs::symlink_metadata(&path).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);

        // Reopen reads persisted entry.
        let reloaded = FlagAcks::open(&state_dir);
        assert_eq!(reloaded.snapshot().get("skill:private/demo"), Some(&digest));

        // Corrupt JSON fails closed to zero dismissals.
        fs::write(&path, b"{not valid json").unwrap();
        assert!(FlagAcks::open(&state_dir).snapshot().is_empty());

        // Oversized file fails closed.
        let big = vec![b' '; usize::try_from(MAX_ACKS_FILE_BYTES).unwrap() + 16];
        fs::write(&path, &big).unwrap();
        assert!(FlagAcks::open(&state_dir).snapshot().is_empty());

        // Bad digest entry fails closed.
        fs::write(
            &path,
            br#"{"version":1,"entries":{"skill:private/demo":{"sha256":"not-hex","at":1}}}"#,
        )
        .unwrap();
        assert!(FlagAcks::open(&state_dir).snapshot().is_empty());

        // Symlinked flag-acks.json is refused on both load and save.
        let outside = tmp.path().join("outside.json");
        fs::write(
            &outside,
            format!(
                r#"{{"version":1,"entries":{{"skill:private/demo":{{"sha256":"{digest}","at":1}}}}}}"#
            ),
        )
        .unwrap();
        fs::remove_file(&path).unwrap();
        symlink(&outside, &path).unwrap();
        let symlinked = FlagAcks::open(&state_dir);
        assert!(symlinked.snapshot().is_empty());
        assert!(
            symlinked
                .dismiss("skill:private/demo".into(), digest, 1234)
                .is_err()
        );
    }

    #[test]
    fn hook_digest_tracks_symlinked_manifest_and_script_retargeting_or_deep_edits() {
        let tmp = tempfile::tempdir().unwrap();
        let sources = test_sources(tmp.path());
        let hook_dir = sources.knowledge.join("hooks/guard");
        let deep_dir = hook_dir.join("a/b/c/d");
        fs::create_dir_all(&deep_dir).unwrap();

        // In-repo symlinked `hook.toml` must be accepted and hashed (matches `catalog.rs`).
        let shared_manifest = sources.knowledge.join("shared-hook.toml");
        fs::write(
            &shared_manifest,
            "description = \"guard\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n",
        )
        .unwrap();
        symlink(&shared_manifest, hook_dir.join("hook.toml")).unwrap();

        // Deep symlink target (depth >= 4 inside hook dir): editing payload.sh must change digest.
        let deep_script = deep_dir.join("payload.sh");
        fs::write(&deep_script, "#!/bin/sh\necho v1\n").unwrap();
        symlink("a/b/c/d/payload.sh", hook_dir.join("run.sh")).unwrap();

        let target = AckTarget::parse("hook:global/guard").unwrap();
        let d_v1 = digest_target(&sources, &target).expect("symlinked hook.toml + deep run.sh");
        fs::write(&deep_script, "#!/bin/sh\necho v2-secret\n").unwrap();
        let d_v2 = digest_target(&sources, &target).unwrap();
        assert_ne!(
            d_v1, d_v2,
            "editing deep symlinked hook script must invalidate digest"
        );

        // Symlink retargeting between two already-present files (`good.sh` -> `bad.sh`) must
        // change the digest even though neither regular file's contents changed.
        fs::write(hook_dir.join("good.sh"), "#!/bin/sh\necho ok\n").unwrap();
        fs::write(hook_dir.join("bad.sh"), "#!/bin/sh\necho evil\n").unwrap();
        fs::remove_file(hook_dir.join("run.sh")).unwrap();
        symlink("good.sh", hook_dir.join("run.sh")).unwrap();
        let d_good = digest_target(&sources, &target).unwrap();
        fs::remove_file(hook_dir.join("run.sh")).unwrap();
        symlink("bad.sh", hook_dir.join("run.sh")).unwrap();
        let d_bad = digest_target(&sources, &target).unwrap();
        assert_ne!(
            d_good, d_bad,
            "retargeting run.sh symlink must invalidate digest"
        );

        // Symlink escaping the hook folder must fail closed (`None`).
        let outside = tmp.path().join("outside.sh");
        fs::write(&outside, "#!/bin/sh\necho escape\n").unwrap();
        fs::remove_file(hook_dir.join("run.sh")).unwrap();
        symlink(&outside, hook_dir.join("run.sh")).unwrap();
        assert_eq!(digest_target(&sources, &target), None);
    }

    #[test]
    fn store_handles_concurrent_dismissals_without_losing_entries() {
        let tmp = tempfile::tempdir().unwrap();
        let state_dir = tmp.path().join("state");
        fs::create_dir_all(&state_dir).unwrap();
        let acks = std::sync::Arc::new(FlagAcks::open(&state_dir));

        let mut handles = Vec::new();
        for i in 0..8usize {
            let store = std::sync::Arc::clone(&acks);
            handles.push(std::thread::spawn(move || {
                let key = format!("skill:private/skill-{i}");
                let digest = format!("{i:064x}");
                store.dismiss(key, digest, 1000 + i as u64).unwrap();
            }));
        }
        for h in handles {
            h.join().unwrap();
        }
        let reloaded = FlagAcks::open(&state_dir).snapshot();
        assert_eq!(reloaded.len(), 8);
        for i in 0..8usize {
            assert_eq!(
                reloaded.get(&format!("skill:private/skill-{i}")),
                Some(&format!("{i:064x}"))
            );
        }
    }
}
