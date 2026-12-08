//! **Add from GitHub**: parse a repository reference, discover skills in its tree using
//! [`GitHub::list_tree`], validate slugs/paths/limits, scan incoming files with
//! `mixtape_core::scan`, and install selected skill(s) in one atomic commit with a
//! `skills` CLI v1.7.0 lock record.

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::Slug;
use mixtape_fs::library::{MAX_BYTES, MAX_FILES, Tree, TreeFile};
use mixtape_fs::lock::{self, Baseline, GitHubSource, LockKind};

use crate::change::{self, RepoChange};
use crate::updates::github::GitHub;
use crate::updates::plan::{self, ScanReport};
use crate::updates::{LockPlace, iso_now, place_of, store_roots};
use crate::{AppError, AppState};

/// Maximum number of candidate skill folders inspected in a single repository discovery.
const MAX_DISCOVERED: usize = 50;

/// Parsed, strictly validated GitHub repository reference.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct GitHubRepoSpec {
    pub owner: String,
    pub repo: String,
    pub git_ref: Option<String>,
    /// Optional repository-relative folder prefix from a `/tree/<ref>/<path>` or
    /// `/blob/<ref>/<path>/SKILL.md` URL. `Some("")` scopes to the repository root skill
    /// alone; `None` discovers skills across the whole repository.
    pub subpath: Option<String>,
}

impl GitHubRepoSpec {
    pub(crate) fn slug(&self) -> String {
        format!("{}/{}", self.owner, self.repo)
    }
}

/// Builds a strictly validated `https://github.com/...` URL for a GitHub repo or skill
/// folder. Returns `None` if any component fails `mixtape_fs::lock` validation.
#[must_use]
pub(crate) fn github_url(
    owner: &str,
    repo: &str,
    git_ref: Option<&str>,
    folder: Option<&str>,
) -> Option<String> {
    if !lock::is_owner(owner) || !lock::is_repo(repo) {
        return None;
    }
    let git_ref = git_ref.map(str::trim).filter(|s| !s.is_empty());
    if let Some(r) = git_ref
        && !lock::is_ref(r)
    {
        return None;
    }
    let folder = folder.map(str::trim).filter(|s| !s.is_empty());
    if let Some(f) = folder
        && !lock::is_safe_rel(f)
    {
        return None;
    }
    let pct_ref = git_ref.map(crate::library_pages::pct_path);
    let pct_folder = folder.map(crate::library_pages::pct_path);
    let url = match (pct_ref.as_deref(), pct_folder.as_deref()) {
        (Some(r), Some(f)) => format!("https://github.com/{owner}/{repo}/tree/{r}/{f}"),
        (None, Some(f)) => format!("https://github.com/{owner}/{repo}/tree/HEAD/{f}"),
        (Some(r), None) => format!("https://github.com/{owner}/{repo}/tree/{r}"),
        (None, None) => format!("https://github.com/{owner}/{repo}"),
    };
    url.starts_with("https://github.com/").then_some(url)
}

/// Parses user input for **Add from GitHub**:
/// - `owner/repo` (with optional `.git`)
/// - `https://github.com/owner/repo` (with optional `.git` or trailing `/`)
/// - `https://github.com/owner/repo/tree/<ref>[/<folder>]`
/// - `https://github.com/owner/repo/blob/<ref>[/<folder>]/SKILL.md`
/// - Optional separate `ref_override` (overrides the branch/tag while keeping any folder
///   prefix from the URL).
///
/// Strictly rejects non-GitHub URLs, HTTP, credentials/userinfo, query strings, fragments,
/// traversal, control characters, CLI option-like leading `-`, and invalid owner/repo/ref/
/// folder names.
pub(crate) fn parse_github_input(
    input: &str,
    ref_override: Option<&str>,
) -> Result<GitHubRepoSpec, String> {
    let raw = input.trim();
    if raw.is_empty() {
        return Err(
            "Enter a GitHub repository (owner/repo or https://github.com/owner/repo).".to_owned(),
        );
    }
    if raw.starts_with('-')
        || raw.chars().any(|c| c.is_control() || c.is_whitespace())
        || raw.contains(['\\', '?', '#'])
    {
        return Err("That doesn't look like a valid GitHub repository.".to_owned());
    }

    let (owner, repo_raw, url_tail, is_blob): (&str, &str, Option<Vec<&str>>, bool) = if raw
        .contains("://")
        || raw.starts_with("git@")
    {
        // Strictly require https://github.com/<owner>/<repo>[/(tree|blob)/...].
        let prefix = "https://github.com/";
        if raw.len() < prefix.len() || !raw[..prefix.len()].eq_ignore_ascii_case(prefix) {
            return Err(
                "Only https://github.com/owner/repo URLs (or owner/repo) are supported.".to_owned(),
            );
        }
        let rest = raw[prefix.len()..].trim_end_matches('/');
        if rest.contains('@') {
            return Err("GitHub URLs with credentials aren't allowed.".to_owned());
        }
        let parts: Vec<&str> = rest.split('/').collect();
        match parts.as_slice() {
            [owner, repo] => (*owner, *repo, None, false),
            [owner, repo, "tree", tail @ ..] if !tail.is_empty() => {
                (*owner, *repo, Some(tail.to_vec()), false)
            }
            [owner, repo, "blob", tail @ ..] if tail.len() >= 2 => {
                if !tail[tail.len() - 1].eq_ignore_ascii_case("skill.md") {
                    return Err(
                        "Link to a repository, a folder (/tree/…), or a SKILL.md file (/blob/…/SKILL.md)."
                            .to_owned(),
                    );
                }
                (*owner, *repo, Some(tail[..tail.len() - 1].to_vec()), true)
            }
            _ => {
                return Err(
                    "Use https://github.com/owner/repo, a /tree/… folder URL, or a /blob/…/SKILL.md URL."
                        .to_owned(),
                );
            }
        }
    } else {
        let trimmed = raw.trim_end_matches('/');
        let parts: Vec<&str> = trimmed.split('/').collect();
        match parts.as_slice() {
            [owner, repo] => (*owner, *repo, None, false),
            _ => {
                return Err("Use owner/repo or https://github.com/owner/repo.".to_owned());
            }
        }
    };

    // Strip a single `.git` suffix before checking `is_repo` so `x/...git` can't become `..`.
    let repo = repo_raw.strip_suffix(".git").unwrap_or(repo_raw);
    if !lock::is_owner(owner) || !lock::is_repo(repo) {
        return Err("Invalid GitHub owner or repository name.".to_owned());
    }

    let override_ref = ref_override.map(str::trim).filter(|s| !s.is_empty());
    let (chosen_ref, subpath) = split_ref_and_subpath(url_tail.as_deref(), is_blob, override_ref);
    if let Some(r) = &chosen_ref
        && !lock::is_ref(r)
    {
        return Err("Invalid git ref (branch or tag name).".to_owned());
    }
    if let Some(sub) = &subpath
        && !sub.is_empty()
        && !lock::is_safe_rel(sub)
    {
        return Err("Invalid skill folder path in URL.".to_owned());
    }

    Ok(GitHubRepoSpec {
        owner: owner.to_owned(),
        repo: repo.to_owned(),
        git_ref: chosen_ref,
        subpath,
    })
}

fn split_ref_and_subpath(
    url_tail: Option<&[&str]>,
    is_blob: bool,
    override_ref: Option<&str>,
) -> (Option<String>, Option<String>) {
    let Some(tail) = url_tail.filter(|t| !t.is_empty()) else {
        return (override_ref.map(str::to_owned), None);
    };
    let root_if_blob = || is_blob.then(String::new);
    if let Some(ov) = override_ref {
        let joined = tail.join("/");
        let sub = if joined == ov {
            root_if_blob()
        } else if let Some(rest) = joined.strip_prefix(&format!("{ov}/")) {
            Some(rest.to_owned())
        } else if tail.len() > 1 {
            Some(tail[1..].join("/"))
        } else {
            root_if_blob()
        };
        return (Some(ov.to_owned()), sub);
    }
    let sub = if tail.len() > 1 {
        Some(tail[1..].join("/"))
    } else {
        root_if_blob()
    };
    (Some(tail[0].to_owned()), sub)
}

/// One valid skill discovered in a GitHub repository, ready for preview and installation.
#[derive(Clone, Debug)]
pub(crate) struct DiscoveredSkill {
    pub slug: Slug,
    pub description: String,
    /// Folder inside the repository (`""` for root `SKILL.md`, `"socratic-tutor"`,
    /// `"skills/pdf"`, ...).
    pub folder: String,
    /// Verified git tree SHA of the skill folder (`skillFolderHash` for v3 global lock).
    pub tree_sha: String,
    /// Files to install (excluding ignored paths like `.DS_Store`, `metadata.json`).
    pub files: Vec<(String, Arc<[u8]>, bool)>,
    /// `computedHash` over all non-unhashed upstream files (for v1 project lock).
    pub computed_hash: String,
    /// Content scanner flags, executable scripts, and auto-start file findings.
    pub scan: ScanReport,
    /// Whether a skill with this slug already exists in the chosen destination.
    pub already_exists: bool,
}

/// A candidate folder containing `SKILL.md` that was refused during discovery.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct RejectedSkill {
    pub folder: String,
    pub reason: String,
}

/// Full outcome of discovering skills in a GitHub repository.
#[derive(Clone, Debug)]
pub(crate) struct DiscoveryResult {
    pub skills: Vec<DiscoveredSkill>,
    pub rejected: Vec<RejectedSkill>,
    pub truncated: bool,
    pub resolved_ref: Option<String>,
    pub resolved_subpath: Option<String>,
}

async fn resolve_candidate_upstream(
    github: &GitHub,
    spec: &GitHubRepoSpec,
    tree: &crate::updates::github::RepoTree,
    folder: &str,
) -> Result<plan::Upstream, String> {
    if !folder.is_empty() && !lock::is_safe_rel(folder) {
        return Err("Unsafe folder path.".to_owned());
    }
    if tree.truncated {
        if folder.is_empty() {
            return Err(
                "Repository listing was truncated; root skill cannot be verified.".to_owned(),
            );
        }
        let sha = tree
            .tree
            .iter()
            .find(|e| e.kind == "tree" && e.path == folder)
            .map(|e| e.sha.clone())
            .ok_or_else(|| {
                "Repository listing was truncated before this folder's tree SHA.".to_owned()
            })?;
        let own = github
            .tree_by_sha(&spec.owner, &spec.repo, &sha)
            .await
            .map_err(|p| p.sentence())?
            .ok_or_else(|| "Skill folder tree could not be found.".to_owned())?;
        return Ok(plan::upstream_of(&own.tree, "", &sha));
    }
    let sha = if folder.is_empty() {
        tree.sha.clone()
    } else {
        tree.tree
            .iter()
            .find(|e| e.kind == "tree" && e.path == folder)
            .map(|e| e.sha.clone())
            .ok_or_else(|| "Missing folder tree SHA.".to_owned())?
    };
    if !plan::folder_sha_holds(&tree.tree, folder, &sha) {
        return Err("Folder tree SHA does not match its entries.".to_owned());
    }
    Ok(plan::upstream_of(&tree.tree, folder, &sha))
}

async fn fetch_candidate_files(
    github: &GitHub,
    spec: &GitHubRepoSpec,
    resolved_ref: Option<&str>,
    folder: &str,
    up: &plan::Upstream,
) -> Result<BTreeMap<String, (Arc<[u8]>, bool)>, String> {
    let mut fetched: BTreeMap<String, (Arc<[u8]>, bool)> = BTreeMap::new();
    let mut total_bytes = 0_u64;
    for (rel, f) in &up.files {
        if lock::is_unhashed_path(rel) {
            continue;
        }
        let repo_path = if folder.is_empty() {
            rel.clone()
        } else {
            format!("{folder}/{rel}")
        };
        let bytes = github
            .blob_at(&spec.owner, &spec.repo, resolved_ref, &repo_path, &f.sha)
            .await
            .map_err(|p| p.sentence())?;
        total_bytes = total_bytes.saturating_add(bytes.len() as u64);
        if total_bytes > MAX_BYTES {
            return Err("Skill exceeds the 20 MB size limit.".to_owned());
        }
        fetched.insert(rel.clone(), (bytes, f.executable));
    }
    Ok(fetched)
}

async fn inspect_candidate(
    github: &GitHub,
    spec: &GitHubRepoSpec,
    resolved_ref: Option<&str>,
    tree: &crate::updates::github::RepoTree,
    folder: &str,
    existing: &BTreeSet<Slug>,
    seen_slugs: &mut BTreeSet<Slug>,
) -> Result<DiscoveredSkill, String> {
    let up = resolve_candidate_upstream(github, spec, tree, folder).await?;
    if up.unsupported {
        return Err("Contains symlinks, submodules, or unsafe file paths.".to_owned());
    }
    if up.side.len() > MAX_FILES || up.files.len() > MAX_FILES {
        return Err(format!("Too many files (over {MAX_FILES})."));
    }
    if up.oversized_blob {
        return Err("Contains a file over the 5 MB per-file limit.".to_owned());
    }
    if up.declared_bytes > MAX_BYTES {
        return Err("Skill exceeds the 20 MB size limit.".to_owned());
    }
    let skill_md_key = up
        .side
        .keys()
        .find(|k| k.eq_ignore_ascii_case("skill.md"))
        .cloned()
        .ok_or_else(|| "SKILL.md is missing or not a regular file.".to_owned())?;
    if let Some(auto) = up.side.keys().find(|p| plan::starts_by_itself_rel(p)) {
        return Err(format!(
            "Contains {auto}, which an agent would start by itself."
        ));
    }

    let fetched = fetch_candidate_files(github, spec, resolved_ref, folder, &up).await?;

    let skill_md_bytes = fetched
        .get(&skill_md_key)
        .map(|(b, _)| b)
        .ok_or_else(|| "SKILL.md could not be read.".to_owned())?;
    let skill_md_text = std::str::from_utf8(skill_md_bytes)
        .map_err(|_| "SKILL.md is not valid UTF-8 text.".to_owned())?;
    let fm = mixtape_fs::parse_skill_frontmatter(skill_md_text)
        .map_err(|why| format!("SKILL.md {why}."))?;

    let raw_name = fm
        .name
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .or_else(|| {
            if folder.is_empty() {
                Some(spec.repo.as_str())
            } else {
                folder.rsplit('/').next()
            }
        })
        .unwrap_or("");
    let slug = Slug::new(raw_name.to_owned()).map_err(|_| {
        format!(
            "Unsafe or invalid skill name {raw_name:?} (must be lowercase a-z, 0-9, and hyphens)."
        )
    })?;
    if !seen_slugs.insert(slug.clone()) {
        return Err(format!("Duplicate skill name '{slug}' in this repository."));
    }

    let hash_inputs: Vec<(&str, &[u8])> = fetched
        .iter()
        .map(|(p, (b, _))| (p.as_str(), &b[..]))
        .collect();
    let computed_hash = lock::computed_hash(&hash_inputs);
    let install_files: Vec<(String, Arc<[u8]>, bool)> = up
        .side
        .keys()
        .filter_map(|rel| {
            let (bytes, exec) = fetched.get(rel)?;
            Some((rel.clone(), Arc::clone(bytes), *exec))
        })
        .collect();
    let scan = plan::scan_incoming_files(
        install_files
            .iter()
            .map(|(p, b, x)| (p.as_str(), &b[..], *x)),
    );
    let already_exists = existing.contains(&slug);

    Ok(DiscoveredSkill {
        slug,
        description: fm.description.trim().to_owned(),
        folder: folder.to_owned(),
        tree_sha: up.sha,
        files: install_files,
        computed_hash,
        scan,
        already_exists,
    })
}

/// Discovers every skill folder (containing `SKILL.md`) in `spec`, verifying tree SHAs,
/// refusing symlinks (`120000`), submodules (`160000`), unsafe names/paths, and oversized
/// folders, and scanning every discovered file with `mixtape_core::scan`.
pub(crate) async fn discover_skills(
    github: &GitHub,
    spec: &GitHubRepoSpec,
    existing: &BTreeSet<Slug>,
) -> Result<DiscoveryResult, String> {
    discover_folders(github, spec, existing, None).await
}

/// Fetches the tree for `spec`. If a `/tree/<ref>/<subpath>` URL's first segment wasn't a
/// branch on its own (for example a slash-containing branch like `release/v1`), shifts up
/// to three path segments onto `git_ref` on `NotFound` before failing.
async fn resolve_tree_for_spec(
    github: &GitHub,
    spec: &GitHubRepoSpec,
    allow_slash_ref_fallback: bool,
) -> Result<
    (
        crate::updates::github::RepoTree,
        Option<String>,
        Option<String>,
    ),
    String,
> {
    let mut cur_ref = spec.git_ref.clone();
    let mut cur_sub = spec.subpath.clone();
    for attempt in 0..=3 {
        match github
            .list_tree(&spec.owner, &spec.repo, cur_ref.as_deref())
            .await
        {
            Ok(tree) => return Ok((tree, cur_ref, cur_sub)),
            Err(crate::updates::github::Problem::NotFound)
                if allow_slash_ref_fallback && attempt < 3 =>
            {
                let (Some(r), Some(sub)) = (cur_ref.as_deref(), cur_sub.as_deref()) else {
                    return Err(crate::updates::github::Problem::NotFound.sentence());
                };
                if sub.is_empty() {
                    return Err(crate::updates::github::Problem::NotFound.sentence());
                }
                let (head, tail) = match sub.split_once('/') {
                    Some((h, t)) => (h, Some(t.to_owned())),
                    None => (sub, None),
                };
                let next_ref = format!("{r}/{head}");
                if !lock::is_ref(&next_ref) {
                    return Err(crate::updates::github::Problem::NotFound.sentence());
                }
                cur_ref = Some(next_ref);
                cur_sub = tail;
            }
            Err(p) => return Err(p.sentence()),
        }
    }
    Err(crate::updates::github::Problem::NotFound.sentence())
}

fn folder_matches_subpath(folder: &str, subpath: Option<&str>) -> bool {
    match subpath {
        None => true,
        Some("") => folder.is_empty(),
        Some(prefix) => {
            folder == prefix
                || folder
                    .strip_prefix(prefix)
                    .is_some_and(|rest| rest.starts_with('/'))
        }
    }
}

async fn discover_folders(
    github: &GitHub,
    spec: &GitHubRepoSpec,
    existing: &BTreeSet<Slug>,
    only_folders: Option<&BTreeSet<&str>>,
) -> Result<DiscoveryResult, String> {
    let (tree, resolved_ref, resolved_subpath) =
        resolve_tree_for_spec(github, spec, only_folders.is_none()).await?;

    let mut folders: BTreeSet<String> = BTreeSet::new();
    for e in &tree.tree {
        if e.kind == "tree" {
            continue;
        }
        let folder = match e.path.rsplit_once('/') {
            Some((dir, file)) if file.eq_ignore_ascii_case("skill.md") => dir.to_owned(),
            None if e.path.eq_ignore_ascii_case("skill.md") => String::new(),
            _ => continue,
        };
        if let Some(wanted) = only_folders {
            if !wanted.contains(folder.as_str()) {
                continue;
            }
        } else if !folder_matches_subpath(&folder, resolved_subpath.as_deref()) {
            continue;
        }
        folders.insert(folder);
    }

    let mut skills = Vec::new();
    let mut rejected = Vec::new();
    let mut seen_slugs: BTreeSet<Slug> = BTreeSet::new();
    for folder in folders.into_iter().take(MAX_DISCOVERED) {
        let shown = if folder.is_empty() {
            "(repository root)".to_owned()
        } else {
            folder.clone()
        };
        match inspect_candidate(
            github,
            spec,
            resolved_ref.as_deref(),
            &tree,
            &folder,
            existing,
            &mut seen_slugs,
        )
        .await
        {
            Ok(skill) => skills.push(skill),
            Err(reason) => rejected.push(RejectedSkill {
                folder: shown,
                reason,
            }),
        }
    }

    Ok(DiscoveryResult {
        skills,
        rejected,
        truncated: tree.truncated,
        resolved_ref,
        resolved_subpath,
    })
}

/// Resolves a destination scope string (`"global"` / `"private"` or a registered project
/// slug) into its [`SkillHome`], repo kind, repo root, and skill parent prefix.
pub(crate) fn resolve_target(
    s: &AppState,
    target: &str,
) -> Result<(SkillHome, RepoKind, PathBuf, &'static str), AppError> {
    if target.is_empty() || target == "global" || target == "private" {
        return Ok((
            SkillHome::Private,
            RepoKind::Knowledge,
            s.sources.knowledge.clone(),
            "skills",
        ));
    }
    let project = s
        .sources
        .projects
        .iter()
        .find(|p| p.name.as_str() == target)
        .ok_or_else(|| AppError::Bad(format!("Unknown project '{target}'.")))?;
    Ok((
        SkillHome::Project(project.name.clone()),
        RepoKind::Project(project.name.clone()),
        project.root.clone(),
        ".agents/skills",
    ))
}

/// Existing skill slugs in `target_home` (for collision detection during discovery/install).
pub(crate) fn existing_slugs_in(
    skills: &[mixtape_core::catalog::Skill],
    target: &SkillHome,
) -> BTreeSet<Slug> {
    skills
        .iter()
        .filter(|sk| match target {
            SkillHome::Private | SkillHome::Public => {
                matches!(sk.home, SkillHome::Private | SkillHome::Public)
            }
            SkillHome::Project(p) => sk.home == SkillHome::Project(p.clone()),
        })
        .map(|sk| sk.name.clone())
        .collect()
}

type LockRecordTuple = (String, GitHubSource, Baseline);

struct InstallPlan {
    repos: Vec<RepoChange>,
    apply: change::Apply,
    outside_global: Option<(Vec<LockRecordTuple>, String)>,
}

fn install_lock_entries(
    spec: &GitHubRepoSpec,
    lock_kind: LockKind,
    picked: &[DiscoveredSkill],
) -> (Vec<LockRecordTuple>, Vec<(String, Tree)>) {
    let entries = picked
        .iter()
        .map(|sk| {
            let src = GitHubSource {
                owner: spec.owner.clone(),
                repo: spec.repo.clone(),
                folder: Some(sk.folder.clone()),
                git_ref: spec.git_ref.clone(),
            };
            let baseline = match lock_kind {
                LockKind::Global => Baseline::Tree(sk.tree_sha.clone()),
                LockKind::Project => Baseline::Content(sk.computed_hash.clone()),
            };
            (sk.slug.to_string(), src, baseline)
        })
        .collect();
    let trees = picked
        .iter()
        .map(|sk| {
            let tree = Tree {
                files: sk
                    .files
                    .iter()
                    .map(|(p, bytes, exec)| TreeFile {
                        rel: PathBuf::from(p),
                        bytes: bytes.to_vec(),
                        executable: *exec,
                    })
                    .collect(),
                skipped: Vec::new(),
            };
            (sk.slug.to_string(), tree)
        })
        .collect();
    (entries, trees)
}

fn build_install_plan(
    s: &AppState,
    spec: &GitHubRepoSpec,
    home: &SkillHome,
    kind: &RepoKind,
    root: &Path,
    prefix: &str,
    picked: &[DiscoveredSkill],
) -> InstallPlan {
    let roots = store_roots(&s.sources);
    let (lock_kind, lock_path, lock_place) = match home {
        SkillHome::Private | SkillHome::Public => {
            let path = s.updates.global_lock.clone();
            let place = place_of(&path, &roots, &s.sources);
            (LockKind::Global, path, place)
        }
        SkillHome::Project(_) => (
            LockKind::Project,
            lock::project_lock_path(root),
            LockPlace::Repo {
                kind: kind.clone(),
                root: root.to_path_buf(),
                rel: lock::PROJECT_LOCK_FILE.to_owned(),
            },
        ),
    };
    let message = if picked.len() == 1 {
        format!("Add skill {} from {}", picked[0].slug, spec.slug())
    } else {
        format!("Add {} skills from {}", picked.len(), spec.slug())
    };
    let paths: Vec<PathBuf> = picked
        .iter()
        .map(|sk| PathBuf::from(format!("{prefix}/{}", sk.slug)))
        .collect();
    let repo_lock = match &lock_place {
        LockPlace::Repo {
            kind: lkind,
            root: lroot,
            rel: lrel,
        } => Some((lkind.clone(), lroot.clone(), lrel.clone())),
        LockPlace::Outside { .. } => None,
    };

    let mut repos = vec![RepoChange {
        kind: kind.clone(),
        root: root.to_path_buf(),
        paths,
        message: message.clone(),
    }];
    if let Some((lkind, lroot, lrel)) = &repo_lock {
        if let Some(r) = repos.iter_mut().find(|r| &r.root == lroot) {
            r.paths.push(PathBuf::from(lrel));
        } else {
            repos.push(RepoChange {
                kind: lkind.clone(),
                root: lroot.clone(),
                paths: vec![PathBuf::from(lrel)],
                message,
            });
        }
    }

    let now = iso_now();
    let (lock_entries, raw_trees) = install_lock_entries(spec, lock_kind, picked);
    let to_write: Vec<(String, Tree)> = raw_trees
        .into_iter()
        .map(|(slug, tree)| (format!("{prefix}/{slug}"), tree))
        .collect();
    let outside_global = (repo_lock.is_none() && lock_kind == LockKind::Global)
        .then(|| (lock_entries.clone(), now.clone()));
    let commit_root = root.to_path_buf();
    let apply: change::Apply = Box::new(move || {
        for (rel, _) in &to_write {
            if commit_root.join(rel).exists() {
                return Err(format!("{rel} already exists; nothing changed."));
            }
        }
        for (rel, tree) in &to_write {
            mixtape_fs::library::write_tree(&commit_root, rel, tree)
                .map_err(|e| format!("Writing {rel} failed: {e}."))?;
        }
        if let Some((_, lroot, lrel)) = repo_lock {
            let mut lock_file = lock::read_or_fresh(&lock_path, lock_kind)
                .map_err(|e| format!("Reading the skills CLI's lock failed: {e}."))?;
            if !lock_file.writable() {
                return Err(format!(
                    "The skills CLI's lock has version {}, which Mixtape doesn't write.",
                    lock_file.version
                ));
            }
            for (name, src, baseline) in &lock_entries {
                if !lock_file.upsert_record(name, src, baseline, &now) {
                    return Err(format!("Could not record '{name}' in the lock file."));
                }
            }
            let text = lock_file.text();
            mixtape_fs::library::write_file(&lroot, &lrel, text.as_bytes())
                .map_err(|e| format!("Writing the lock failed: {e}."))?;
        }
        Ok(())
    });

    InstallPlan {
        repos,
        apply,
        outside_global,
    }
}

/// Plans and commits installing `selected_folders` from `spec` into `target` in one atomic
/// change, verifying each selected folder's pinned `tree_sha` from the discovery step before
/// writing, and updating project `skills-lock.json` inside the commit or global
/// `.skill-lock.json` atomically after the commit succeeds.
pub(crate) async fn install_selected(
    s: &AppState,
    actor: change::Actor<'_>,
    spec: &GitHubRepoSpec,
    target: &str,
    selected_folders: &[String],
    pins: &BTreeMap<String, String>,
) -> Result<change::Outcome, change::ChangeError> {
    actor.authorise(s)?;
    if selected_folders.is_empty() {
        return Err(change::ChangeError::Refused(
            "Select at least one skill to install; nothing changed.".to_owned(),
        ));
    }
    let wanted: BTreeSet<&str> = selected_folders.iter().map(String::as_str).collect();
    for folder in &wanted {
        match pins.get(*folder) {
            Some(sha) if crate::updates::github::is_sha(sha) => {}
            _ => {
                return Err(change::ChangeError::Refused(
                    "Missing discovery pin for one or more selected skills; discover again."
                        .to_owned(),
                ));
            }
        }
    }
    let (home, kind, root, prefix) = resolve_target(s, target).map_err(|e| match e {
        AppError::Bad(m) => change::ChangeError::Refused(m),
        _ => change::ChangeError::Refused("Unknown install destination.".to_owned()),
    })?;
    let snap = s
        .snapshot()
        .await
        .map_err(|_| change::ChangeError::Refused("Could not read the store.".to_owned()))?;
    let existing = existing_slugs_in(&snap.catalog.skills, &home);
    let discovered = discover_folders(&s.updates.github, spec, &existing, Some(&wanted))
        .await
        .map_err(change::ChangeError::Refused)?;

    let mut picked: Vec<DiscoveredSkill> = Vec::new();
    for skill in discovered.skills {
        if wanted.contains(skill.folder.as_str()) {
            let expected = pins.get(skill.folder.as_str()).map(String::as_str);
            if expected != Some(skill.tree_sha.as_str()) {
                return Err(change::ChangeError::Refused(format!(
                    "'{}' changed on GitHub since you looked; discover again to review the new version.",
                    skill.slug
                )));
            }
            if skill.already_exists {
                return Err(change::ChangeError::Refused(format!(
                    "A skill named '{}' already exists there; nothing changed.",
                    skill.slug
                )));
            }
            picked.push(skill);
        }
    }
    if picked.len() != wanted.len() {
        return Err(change::ChangeError::Refused(
            "One or more selected skills changed or could not be verified from GitHub; discover again."
                .to_owned(),
        ));
    }

    let plan = build_install_plan(s, spec, &home, &kind, &root, prefix, &picked);
    let outcome = change::commit_as(s, actor, plan.repos, plan.apply).await?;
    if let Some((entries, now)) = plan.outside_global
        && matches!(outcome, change::Outcome::Committed { .. })
    {
        s.updates.upsert_global_lock_records(&entries, &now).await;
    }
    Ok(outcome)
}

/// Finds the skills in a GitHub repository and installs the ones named (every one when
/// none is), as one commit by `actor`, through the same discovery and pinned install the
/// Add from GitHub page uses. A skill the content scanner flags, or one with a script
/// that runs, is refused: the owner reviews those on the page.
pub(crate) async fn install_named(
    s: &AppState,
    actor: change::Actor<'_>,
    repo: &str,
    git_ref: Option<&str>,
    target: &str,
    names: &[String],
) -> Result<(change::Outcome, Vec<String>), change::ChangeError> {
    actor.authorise(s)?;
    let spec = parse_github_input(repo, git_ref).map_err(change::ChangeError::Refused)?;
    let (home, ..) = resolve_target(s, target).map_err(|_| {
        change::ChangeError::Refused(format!(
            "Unknown destination {target:?}; use private or a registered project."
        ))
    })?;
    let snap = s
        .snapshot()
        .await
        .map_err(|_| change::ChangeError::Refused("Couldn't read the store.".to_owned()))?;
    let existing = existing_slugs_in(&snap.catalog.skills, &home);
    let found = discover_skills(&s.updates.github, &spec, &existing)
        .await
        .map_err(change::ChangeError::Refused)?;
    let picked: Vec<&DiscoveredSkill> = found
        .skills
        .iter()
        .filter(|k| names.is_empty() || names.iter().any(|n| n == k.slug.as_str()))
        .collect();
    if picked.is_empty() {
        let seen: Vec<&str> = found.skills.iter().map(|k| k.slug.as_str()).collect();
        return Err(change::ChangeError::Refused(if seen.is_empty() {
            "No skill (a folder with SKILL.md) was found there; nothing changed.".to_owned()
        } else {
            format!("None of those skills is there; found: {}.", seen.join(", "))
        }));
    }
    for k in &picked {
        if k.already_exists {
            return Err(change::ChangeError::Refused(format!(
                "A skill named {} already exists there; nothing changed.",
                k.slug
            )));
        }
        if !k.scan.is_strictly_clean() {
            return Err(change::ChangeError::Refused(format!(
                "{} needs a look first ({}); add it on the hub's Add from GitHub page.",
                k.slug,
                k.scan.reasons().join("; ")
            )));
        }
    }
    let folders: Vec<String> = picked.iter().map(|k| k.folder.clone()).collect();
    let pins = picked
        .iter()
        .map(|k| (k.folder.clone(), k.tree_sha.clone()))
        .collect();
    let files = picked.iter().map(|k| k.slug.to_string()).collect();
    let resolved_spec = GitHubRepoSpec {
        owner: spec.owner,
        repo: spec.repo,
        git_ref: found.resolved_ref,
        subpath: found.resolved_subpath,
    };
    let outcome = install_selected(s, actor, &resolved_spec, target, &folders, &pins).await?;
    Ok((outcome, files))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_supported_github_inputs_and_rejects_unsafe_ones() {
        assert_eq!(
            parse_github_input("janestreet/agent_skills", None).unwrap(),
            GitHubRepoSpec {
                owner: "janestreet".to_owned(),
                repo: "agent_skills".to_owned(),
                git_ref: None,
                subpath: None,
            }
        );
        assert_eq!(
            parse_github_input("https://github.com/acme/skills.git", None).unwrap(),
            GitHubRepoSpec {
                owner: "acme".to_owned(),
                repo: "skills".to_owned(),
                git_ref: None,
                subpath: None,
            }
        );
        assert_eq!(
            parse_github_input("https://github.com/acme/skills/", None).unwrap(),
            GitHubRepoSpec {
                owner: "acme".to_owned(),
                repo: "skills".to_owned(),
                git_ref: None,
                subpath: None,
            }
        );
        // Folder URLs split the branch/tag from the repository-relative subfolder.
        assert_eq!(
            parse_github_input(
                "https://github.com/cursor/plugins/tree/main/harness/pstack/claude-code/skills/create-verification-skill",
                None,
            )
            .unwrap(),
            GitHubRepoSpec {
                owner: "cursor".to_owned(),
                repo: "plugins".to_owned(),
                git_ref: Some("main".to_owned()),
                subpath: Some(
                    "harness/pstack/claude-code/skills/create-verification-skill".to_owned()
                ),
            }
        );
        // Typing the branch in "Branch or tag" keeps the subfolder from the URL.
        assert_eq!(
            parse_github_input(
                "https://github.com/cursor/plugins/tree/main/harness/pstack/claude-code/skills/create-verification-skill",
                Some("main"),
            )
            .unwrap(),
            GitHubRepoSpec {
                owner: "cursor".to_owned(),
                repo: "plugins".to_owned(),
                git_ref: Some("main".to_owned()),
                subpath: Some(
                    "harness/pstack/claude-code/skills/create-verification-skill".to_owned()
                ),
            }
        );
        // Slash-containing branch override strips the full branch prefix from the URL.
        assert_eq!(
            parse_github_input(
                "https://github.com/acme/skills/tree/release/v1/skills/foo",
                Some("release/v1"),
            )
            .unwrap(),
            GitHubRepoSpec {
                owner: "acme".to_owned(),
                repo: "skills".to_owned(),
                git_ref: Some("release/v1".to_owned()),
                subpath: Some("skills/foo".to_owned()),
            }
        );
        // Separate git_ref overrides URL ref.
        assert_eq!(
            parse_github_input("https://github.com/acme/skills/tree/old", Some("release-2"))
                .unwrap(),
            GitHubRepoSpec {
                owner: "acme".to_owned(),
                repo: "skills".to_owned(),
                git_ref: Some("release-2".to_owned()),
                subpath: None,
            }
        );
    }

    #[test]
    fn parses_blob_skill_md_urls() {
        // Direct SKILL.md /blob/ URLs resolve to their containing folder (or root).
        assert_eq!(
            parse_github_input(
                "https://github.com/acme/skills/blob/main/skills/pdf/SKILL.md",
                None,
            )
            .unwrap(),
            GitHubRepoSpec {
                owner: "acme".to_owned(),
                repo: "skills".to_owned(),
                git_ref: Some("main".to_owned()),
                subpath: Some("skills/pdf".to_owned()),
            }
        );
        assert_eq!(
            parse_github_input("https://github.com/acme/skills/blob/main/SKILL.md", None).unwrap(),
            GitHubRepoSpec {
                owner: "acme".to_owned(),
                repo: "skills".to_owned(),
                git_ref: Some("main".to_owned()),
                subpath: Some(String::new()),
            }
        );
    }

    #[test]
    fn rejects_unsafe_github_inputs() {
        for bad in [
            "",
            "   ",
            "acme",
            "acme/repo/extra",
            "http://github.com/acme/skills",
            "https://gitlab.com/acme/skills",
            "https://github.com.evil.test/acme/skills",
            "https://user:pass@github.com/acme/skills",
            "git@github.com:acme/skills.git",
            "file:///etc/passwd",
            "-flag/repo",
            "acme/..",
            "acme/...git",
            "../acme/skills",
            "acme/skills?foo=1",
            "acme/skills#frag",
            "acme/skills\nnewline",
            "https://github.com/acme/skills/blob/main/README.md",
            "https://github.com/acme/skills/tree/../escape",
            "https://github.com/acme/skills/tree/main/../escape",
            "https://github.com/acme/skills/tree/-badref",
        ] {
            assert!(
                parse_github_input(bad, None).is_err(),
                "expected rejection for {bad:?}"
            );
        }
        assert!(parse_github_input("acme/skills", Some("-opt")).is_err());
        assert!(parse_github_input("acme/skills", Some("a..b")).is_err());
    }

    #[test]
    fn builds_only_validated_github_urls() {
        assert_eq!(
            github_url("acme", "skills", None, None).as_deref(),
            Some("https://github.com/acme/skills")
        );
        assert_eq!(
            github_url("acme", "skills", Some("main"), Some("skills/pdf")).as_deref(),
            Some("https://github.com/acme/skills/tree/main/skills/pdf")
        );
        assert_eq!(
            github_url("acme", "skills", None, Some("skills/pdf")).as_deref(),
            Some("https://github.com/acme/skills/tree/HEAD/skills/pdf")
        );
        assert_eq!(
            github_url("acme", "skills", Some("v1.0"), Some("")).as_deref(),
            Some("https://github.com/acme/skills/tree/v1.0")
        );
        assert!(github_url("../evil", "skills", None, None).is_none());
        assert!(github_url("acme", "..", None, None).is_none());
        assert!(github_url("acme", "skills", Some("-badref"), None).is_none());
        assert!(github_url("acme", "skills", Some("main"), Some("../escape")).is_none());
    }
}
