use std::io::{self, Read as _};
use std::ops::Range;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};

use cap_std::ambient_authority;
use cap_std::fs::Dir;
use cap_std::fs::PermissionsExt as _;
use mixtape_core::catalog::{
    Catalog, HookDef, HookManifest, InstructionFile, MemoryFrontmatter, MemoryPage, Problem, Skill,
    SkillFrontmatter, SkillHome, split_frontmatter,
};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_core::scan::{Flag, Format, not_scanned, scan};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_harness::commands::quote_plain_values;
use serde::de::DeserializeOwned;

use crate::paths::Sources;
use crate::read_cache::{PathKey, ReadCache, StatKey};

/// Files bigger than this are skipped with a problem instead of read.
const MAX_FILE_BYTES: u64 = 1024 * 1024;
/// A skill folder listing stops after this many files.
const MAX_LISTED_FILES: usize = 200;
/// Memory pages read per snapshot; more are reported, not silently dropped.
const MAX_MEMORY_PAGES: usize = 5000;
/// Skills read from one home.
const MAX_SKILLS_PER_HOME: usize = 2000;
/// Bytes read for one snapshot. A huge or hostile repo can't exhaust memory.
const MAX_SNAPSHOT_BYTES: u64 = 64 * 1024 * 1024;
const MAX_DEPTH: usize = 4;
/// Bytes of a skill's other files (scripts, references) scanned per skill.
const SKILL_FILES_BUDGET: u64 = 4 * 1024 * 1024;

/// Parses a `SKILL.md`'s frontmatter the same way [`load_catalog`] does (accepting unquoted
/// colons in plain YAML values).
///
/// # Errors
/// When the frontmatter delimiter is broken or the YAML cannot be parsed.
pub fn parse_skill_frontmatter(text: &str) -> Result<SkillFrontmatter, String> {
    match split_frontmatter(text) {
        Ok((None, _)) => Ok(SkillFrontmatter::default()),
        Ok((Some(fm), _)) if fm.0.trim().is_empty() => Ok(SkillFrontmatter::default()),
        Ok((Some(fm), _)) => match serde_yaml_ng::from_str::<SkillFrontmatter>(fm.0) {
            Ok(parsed) => Ok(parsed),
            Err(e) => serde_yaml_ng::from_str::<SkillFrontmatter>(&quote_plain_values(fm.0))
                .map_err(|_| format!("frontmatter isn't valid YAML: {e}")),
        },
        Err(e) => Err(e.to_string()),
    }
}

/// Reads everything in the store. Never fails as a whole: anything unreadable becomes a
/// [`Problem`] next to the items that did load.
#[must_use]
pub fn load_catalog(sources: &Sources) -> Catalog {
    load_catalog_with(sources, None)
}

/// [`load_catalog`], with the content scanner's answers taken from `cache` where it
/// already holds them (the same answers: it is keyed by the bytes). For the hub's page
/// snapshot only; anything that is sent or signed calls [`load_catalog`].
///
/// Files are read one after another, in the same order and against the same budgets, and
/// the scanner then runs on what was read on several threads; the result is the same as
/// scanning each file as it is read.
#[must_use]
pub fn load_catalog_with(sources: &Sources, cache: Option<&ReadCache>) -> Catalog {
    let mut r = Reader {
        sources,
        catalog: Catalog::default(),
        bytes: 0,
        cache,
        jobs: Vec::new(),
        ranges: Ranges::default(),
    };

    if let Some(knowledge) = r.open_root(&sources.knowledge) {
        r.load_instruction(&knowledge, &sources.knowledge, "AGENTS.md", &Scope::Global);
        r.load_skills(
            &knowledge,
            &sources.knowledge,
            "skills",
            &SkillHome::Private,
        );
        r.load_memory(
            &knowledge,
            &sources.knowledge,
            "memory",
            &Scope::Global,
            None,
        );
        r.load_hooks(&knowledge, &sources.knowledge, "hooks", &Scope::Global);
        r.load_mcp(&knowledge, &sources.knowledge);
        match crate::library::read_placements(&sources.knowledge) {
            Ok((placements, _)) => r.catalog.placements = placements,
            Err(e) => {
                r.catalog.placements_error = Some(e.to_string());
                r.problem(
                    &sources
                        .knowledge
                        .join(mixtape_core::catalog::PLACEMENTS_FILE),
                    e.to_string(),
                );
            }
        }
    }
    if let Some(public) = &sources.public_skills
        && let Some(dir) = r.open_root(public)
    {
        r.load_skills(&dir, public, ".", &SkillHome::Public);
    }
    for project in &sources.projects {
        // Claude Code keeps its own notes per repo, outside the repo.
        let claude_memory = mixtape_harness::claude_project_memory(&sources.home, &project.root);
        if let Ok(dir) = Dir::open_ambient_dir(&claude_memory, ambient_authority()) {
            let scope = Scope::Project(project.name.clone());
            r.load_memory(
                &dir,
                &claude_memory,
                ".",
                &scope,
                Some(HarnessKind::ClaudeCode),
            );
        }
        let Some(dir) = r.open_root(&project.root) else {
            continue;
        };
        let scope = Scope::Project(project.name.clone());
        for file in ["AGENTS.md", "CLAUDE.md"] {
            r.load_instruction(&dir, &project.root, file, &scope);
        }
        let home = SkillHome::Project(project.name.clone());
        r.load_skills(&dir, &project.root, ".agents/skills", &home);
        r.load_hooks(&dir, &project.root, ".agents/hooks", &scope);
    }

    r.flag_all();
    shadowed(&mut r.catalog);
    r.catalog.sort();
    r.catalog
}

/// A global skill limited to projects that hold their own skill of its name: in each of
/// them the project's copy wins and mxtp doesn't link the global one, so the owner
/// sees it here, on the skill (the Skills page's reasons, Home's To review), rather than
/// as a machine's fault.
fn shadowed(catalog: &mut Catalog) {
    let mut found = Vec::new();
    for skill in &catalog.skills {
        if !matches!(skill.home, SkillHome::Private | SkillHome::Public) {
            continue;
        }
        let Some(only) = &catalog
            .placements
            .of(&skill.home, &skill.name)
            .only_projects
        else {
            continue;
        };
        let own: Vec<&Slug> = only
            .iter()
            .filter(|p| {
                catalog
                    .skills
                    .iter()
                    .any(|s| s.name == skill.name && s.home == SkillHome::Project((*p).clone()))
            })
            .collect();
        let message = match own.as_slice() {
            [] => continue,
            [one] if only.len() == 1 => format!(
                "{one} has its own {} skill, so this global one is used nowhere",
                skill.name
            ),
            many => format!(
                "{} {} their own {} skill, so this global one isn't used there",
                many.iter()
                    .map(|p| p.as_str())
                    .collect::<Vec<_>>()
                    .join(", "),
                if many.len() == 1 { "has" } else { "have" },
                skill.name
            ),
        };
        found.push(Problem {
            path: skill.path.trim_end_matches("/SKILL.md").to_owned(),
            message,
        });
    }
    catalog.problems.extend(found);
}

/// One piece of a catalog item's flags, worked out after every file is read.
enum Job {
    /// Scan this text; the flags name `file` when there is one.
    Text {
        text: String,
        format: Format,
        file: Option<String>,
    },
    /// Scan a file's bytes (if UTF-8), and remember in the cache which bytes it held.
    File {
        path: PathBuf,
        key: PathKey,
        seen_ns: i128,
        bytes: Vec<u8>,
        format: Format,
        file: String,
    },
    /// Flags already known.
    Ready(Vec<Flag>),
}

impl Job {
    fn run(&self, cache: Option<&ReadCache>) -> Vec<Flag> {
        let tag = |flags: Vec<Flag>, file: Option<&str>| match file {
            Some(f) => flags.into_iter().map(|x| x.in_file(f)).collect(),
            None => flags,
        };
        match self {
            Self::Text { text, format, file } => {
                let flags = cache.map_or_else(|| scan(text, *format), |c| c.scan(text, *format));
                tag(flags, file.as_deref())
            }
            Self::File {
                path,
                key,
                seen_ns,
                bytes,
                format,
                file,
            } => {
                let flags = match cache {
                    Some(c) => c.scan_file(path, key.clone(), *seen_ns, bytes, *format),
                    None => {
                        std::str::from_utf8(bytes).map_or_else(|_| Vec::new(), |t| scan(t, *format))
                    }
                };
                tag(flags, Some(file))
            }
            Self::Ready(flags) => flags.clone(),
        }
    }
}

/// Which jobs make each item's flags, item by item in the order they were added.
#[derive(Default)]
struct Ranges {
    instructions: Vec<Range<usize>>,
    skills: Vec<Range<usize>>,
    memory: Vec<Range<usize>>,
    hooks: Vec<Range<usize>>,
}

/// Runs every job, on up to eight threads, each result in its job's place.
fn run_jobs(jobs: &[Job], cache: Option<&ReadCache>) -> Vec<Vec<Flag>> {
    let workers = std::thread::available_parallelism()
        .map_or(1, std::num::NonZero::get)
        .min(8)
        .min(jobs.len() / 4 + 1);
    if workers <= 1 {
        return jobs.iter().map(|j| j.run(cache)).collect();
    }
    let next = AtomicUsize::new(0);
    let mut done: Vec<(usize, Vec<Flag>)> = std::thread::scope(|s| {
        let handles: Vec<_> = (0..workers)
            .map(|_| {
                s.spawn(|| {
                    let mut mine = Vec::new();
                    loop {
                        let i = next.fetch_add(1, Ordering::Relaxed);
                        let Some(job) = jobs.get(i) else { break };
                        mine.push((i, job.run(cache)));
                    }
                    mine
                })
            })
            .collect();
        handles
            .into_iter()
            .flat_map(|h| h.join().unwrap_or_else(|e| std::panic::resume_unwind(e)))
            .collect()
    });
    done.sort_unstable_by_key(|(i, _)| *i);
    done.into_iter().map(|(_, f)| f).collect()
}

struct Reader<'a> {
    sources: &'a Sources,
    catalog: Catalog,
    bytes: u64,
    cache: Option<&'a ReadCache>,
    /// Scanning still to do, item by item (`ranges`).
    jobs: Vec<Job>,
    ranges: Ranges,
}

impl Reader<'_> {
    /// Scans everything read, then gives each item its flags.
    fn flag_all(&mut self) {
        let results = run_jobs(&self.jobs, self.cache);
        let flags = |r: &Range<usize>| results[r.clone()].concat();
        let c = &mut self.catalog;
        for (item, r) in c.instructions.iter_mut().zip(&self.ranges.instructions) {
            item.flags = flags(r);
        }
        for (item, r) in c.skills.iter_mut().zip(&self.ranges.skills) {
            item.flags = flags(r);
        }
        for (item, r) in c.memory.iter_mut().zip(&self.ranges.memory) {
            item.flags = flags(r);
        }
        for (item, r) in c.hooks.iter_mut().zip(&self.ranges.hooks) {
            item.flags = flags(r);
        }
        self.jobs.clear();
    }

    /// Adds a text to scan for the item being read.
    fn scan_later(&mut self, text: &str, format: Format, file: Option<&str>) {
        self.jobs.push(Job::Text {
            text: text.to_owned(),
            format,
            file: file.map(str::to_owned),
        });
    }

    fn problem(&mut self, path: &Path, message: impl Into<String>) {
        self.catalog.problems.push(Problem {
            path: self.sources.display(path),
            message: message.into(),
        });
    }

    fn open_root(&mut self, root: &Path) -> Option<Dir> {
        match Dir::open_ambient_dir(root, ambient_authority()) {
            Ok(dir) => Some(dir),
            Err(e) => {
                self.problem(root, format!("can't open: {e}"));
                None
            }
        }
    }

    /// Opens a folder inside `dir`. A missing folder is normal and returns None quietly.
    fn open_sub(&mut self, dir: &Dir, root: &Path, rel: &str) -> Option<Dir> {
        if rel == "." {
            return dir.try_clone().ok();
        }
        match dir.open_dir(rel) {
            Ok(d) => Some(d),
            Err(e) if e.kind() == io::ErrorKind::NotFound => None,
            Err(e) => {
                self.problem(&root.join(rel), format!("can't open: {}", describe(&e)));
                None
            }
        }
    }

    /// Reads a text file at `rel` inside `dir`, following links only while they stay
    /// inside `dir`. Missing files return None quietly; other failures are reported.
    fn read_text(&mut self, dir: &Dir, shown: &Path, rel: &str) -> Option<String> {
        match self.try_read(dir, shown, rel) {
            Read::Text(text) => Some(text),
            Read::Missing | Read::Failed => None,
        }
    }

    fn try_read(&mut self, dir: &Dir, shown: &Path, rel: &str) -> Read {
        match dir.metadata(rel) {
            Ok(m) if m.len() > MAX_FILE_BYTES => {
                self.problem(
                    shown,
                    format!("skipped: larger than {MAX_FILE_BYTES} bytes"),
                );
                return Read::Failed;
            }
            Ok(m) if !m.is_file() => {
                self.problem(shown, "skipped: not a regular file");
                return Read::Failed;
            }
            Ok(_) => {}
            Err(e) if e.kind() == io::ErrorKind::NotFound && dir.symlink_metadata(rel).is_err() => {
                return Read::Missing;
            }
            Err(e) => {
                self.problem(shown, format!("can't read: {}", describe(&e)));
                return Read::Failed;
            }
        }
        if let Some(reason) = hidden_link_target(dir, rel) {
            self.problem(shown, reason);
            return Read::Failed;
        }
        if self.bytes > MAX_SNAPSHOT_BYTES {
            self.problem(shown, "skipped: the store is over Mixtape's read budget");
            return Read::Failed;
        }
        // Read at most the limit, even if the file grew since the size check.
        let mut text = String::new();
        let read = dir
            .open(rel)
            .and_then(|f| f.take(MAX_FILE_BYTES + 1).read_to_string(&mut text));
        match read {
            Ok(n) if n as u64 > MAX_FILE_BYTES => {
                self.problem(
                    shown,
                    format!("skipped: larger than {MAX_FILE_BYTES} bytes"),
                );
                Read::Failed
            }
            Ok(n) => {
                self.bytes += n as u64;
                Read::Text(text)
            }
            Err(e) => {
                self.problem(shown, format!("can't read: {}", describe(&e)));
                Read::Failed
            }
        }
    }

    /// Splits off and parses frontmatter. A bad block is reported and treated as empty.
    fn parse_front<T: DeserializeOwned + Default>(
        &mut self,
        shown: &Path,
        text: &str,
    ) -> (T, String) {
        match split_frontmatter(text) {
            Ok((None, body)) => (T::default(), body.to_owned()),
            Ok((Some(fm), body)) if fm.0.trim().is_empty() => (T::default(), body.to_owned()),
            Ok((Some(fm), body)) => match serde_yaml_ng::from_str::<T>(fm.0) {
                Ok(parsed) => (parsed, body.to_owned()),
                // Harnesses accept `description: text: with colons` unquoted; so does Mixtape.
                Err(e) => {
                    if let Ok(parsed) = serde_yaml_ng::from_str::<T>(&quote_plain_values(fm.0)) {
                        (parsed, body.to_owned())
                    } else {
                        self.problem(shown, format!("frontmatter isn't valid YAML: {e}"));
                        (T::default(), body.to_owned())
                    }
                }
            },
            Err(e) => {
                self.problem(shown, e.to_string());
                (T::default(), text.to_owned())
            }
        }
    }

    fn load_instruction(&mut self, dir: &Dir, root: &Path, file: &str, scope: &Scope) {
        let shown = root.join(file);
        if let Some(text) = self.read_text(dir, &shown, file) {
            let start = self.jobs.len();
            self.scan_later(&text, Format::Markdown, None);
            self.ranges.instructions.push(start..self.jobs.len());
            self.catalog.instructions.push(InstructionFile {
                scope: scope.clone(),
                file_name: file.to_owned(),
                path: self.sources.display(&shown),
                flags: Vec::new(),
                body: Untrusted::new(Markdown(text)),
            });
        }
    }

    fn load_skills(&mut self, dir: &Dir, root: &Path, rel: &str, home: &SkillHome) {
        let Some(skills) = self.open_sub(dir, root, rel) else {
            return;
        };
        let mut count = 0;
        let base = if rel == "." {
            root.to_path_buf()
        } else {
            root.join(rel)
        };
        for (name, kind) in self.list(&skills, &base) {
            let shown = base.join(&name);
            match kind {
                EntryKind::Symlink => {
                    self.problem(
                        &shown,
                        "is a symlink; Mixtape doesn't follow links in the store",
                    );
                    continue;
                }
                EntryKind::File => continue,
                EntryKind::Dir => {}
            }
            count += 1;
            if count > MAX_SKILLS_PER_HOME {
                self.problem(
                    &base,
                    format!("only the first {MAX_SKILLS_PER_HOME} skills are read"),
                );
                break;
            }
            let Ok(slug) = Slug::new(name.clone()) else {
                self.problem(
                    &shown,
                    "skill folder name must be lowercase a-z, 0-9 and hyphens",
                );
                continue;
            };
            let Some(folder) = self.open_sub(&skills, &base, &name) else {
                continue;
            };
            let skill_md = shown.join("SKILL.md");
            let text = match self.try_read(dir, &skill_md, &join(rel, &format!("{name}/SKILL.md")))
            {
                Read::Text(text) => text,
                Read::Missing if rel != "." => {
                    self.problem(&shown, "folder has no SKILL.md");
                    continue;
                }
                Read::Missing | Read::Failed => continue,
            };
            let (fm, body): (SkillFrontmatter, String) = self.parse_front(&skill_md, &text);
            let mut files = Vec::new();
            self.walk(
                &folder,
                &shown,
                "",
                0,
                (MAX_LISTED_FILES, false),
                &mut files,
            );
            files.retain(|f| f != "SKILL.md");
            let executables = files
                .iter()
                .filter(|f| {
                    folder
                        .symlink_metadata(f.as_str())
                        .is_ok_and(|m| m.is_file() && m.permissions().mode() & 0o111 != 0)
                })
                .cloned()
                .collect();
            // The same rule mxtp applies before installing, so the hub never shows as
            // fine a skill that no machine will get.
            // A project's own skill is read in place by agents that read `.agents/skills`;
            // only the links Mixtape makes for the others are skipped.
            let skipped = crate::library::installable_folder(&shown, "SKILL.md", Some(root))
                .err()
                .map(|why| match home {
                    SkillHome::Project(_) => format!("Not linked: {why}"),
                    SkillHome::Private | SkillHome::Public => format!("Skipped: {why}"),
                });
            if let Some(why) = &skipped {
                self.problem(&shown, why.clone());
            }
            let start = self.jobs.len();
            self.scan_later(&text, Format::Markdown, None);
            self.scan_other_files(&folder, &shown, &files);
            self.ranges.skills.push(start..self.jobs.len());
            self.catalog.skills.push(Skill {
                declared_name: fm.name.as_ref().filter(|n| *n != slug.as_str()).cloned(),
                author: fm.resolved_author(),
                homepage: fm.resolved_homepage(),
                source: fm.resolved_source(),
                requires: fm.resolved_requires(),
                name: slug,
                home: home.clone(),
                description: fm.description.trim().to_owned(),
                path: self.sources.display(&skill_md),
                files,
                executables,
                skipped,
                body: Untrusted::new(Markdown(body)),
                flags: Vec::new(),
            });
        }
    }

    /// Flags in a skill's other files. Text files are scanned within the budgets; a text
    /// file past them is flagged as not scanned; files that aren't UTF-8 text (images,
    /// archives) are skipped. With a cache, a file whose stat shows it unchanged since it
    /// was last read isn't read again: it counts against the budgets as if it were.
    fn scan_other_files(&mut self, folder: &Dir, shown: &Path, files: &[String]) {
        let mut used = 0u64;
        for file in files {
            let Ok(meta) = folder.metadata(file) else {
                continue;
            };
            if !meta.is_file() {
                continue;
            }
            let size = meta.len();
            if size > MAX_FILE_BYTES
                || used + size > SKILL_FILES_BUDGET
                || self.bytes + size > MAX_SNAPSHOT_BYTES
            {
                if looks_like_text(folder, file) {
                    self.jobs.push(Job::Ready(vec![
                        not_scanned("Too large to check, or past what Mixtape reads for one skill")
                            .in_file(file),
                    ]));
                }
                continue;
            }
            let format = Format::of(file);
            let path = shown.join(file);
            let seen_ns = ReadCache::now();
            // Only a plain file (not a link) is remembered by its stat.
            let key = self.cache.and_then(|_| {
                folder
                    .symlink_metadata(file)
                    .ok()
                    .filter(cap_std::fs::Metadata::is_file)
                    .map(|l| PathKey {
                        lstat: StatKey::of_cap(&l),
                        link: None,
                    })
            });
            if let (Some(cache), Some(key)) = (self.cache, &key)
                && key.lstat.size == size
                && let Some(flags) = cache.scan_unread(&path, key, format)
            {
                used += size;
                self.bytes += size;
                self.jobs.push(Job::Ready(
                    flags.into_iter().map(|f| f.in_file(file)).collect(),
                ));
                continue;
            }
            let mut bytes = Vec::new();
            let read = folder
                .open(file)
                .and_then(|f| f.take(MAX_FILE_BYTES).read_to_end(&mut bytes));
            let Ok(n) = read else {
                continue;
            };
            used += n as u64;
            self.bytes += n as u64;
            match key {
                Some(key) if self.cache.is_some() => self.jobs.push(Job::File {
                    path,
                    key,
                    seen_ns,
                    bytes,
                    format,
                    file: file.clone(),
                }),
                _ => {
                    if let Ok(text) = String::from_utf8(bytes) {
                        self.jobs.push(Job::Text {
                            text,
                            format,
                            file: Some(file.clone()),
                        });
                    }
                }
            }
        }
    }

    fn load_memory(
        &mut self,
        root_dir: &Dir,
        root: &Path,
        rel: &str,
        scope: &Scope,
        kept_by: Option<HarnessKind>,
    ) {
        let Some(memory) = self.open_sub(root_dir, root, rel) else {
            return;
        };
        let base = if rel == "." {
            root.to_path_buf()
        } else {
            root.join(rel)
        };
        let mut files = Vec::new();
        // Notes may be links: the read follows a link and flags one to a hidden file.
        self.walk(&memory, &base, "", 0, (MAX_MEMORY_PAGES, true), &mut files);
        if files.len() >= MAX_MEMORY_PAGES {
            self.problem(
                &base,
                format!("only the first {MAX_MEMORY_PAGES} memory files are read"),
            );
        }
        for rel in files {
            let Some(stem) = rel.strip_suffix(".md") else {
                continue;
            };
            // Index pages are maps of the other pages, not facts.
            let file = rel.rsplit('/').next().unwrap_or(&rel);
            if file == "index.md" || file == "MEMORY.md" {
                continue;
            }
            let shown = base.join(&rel);
            let in_repo = join(rel_dir(rel_base(&base, root)), &rel);
            // Store-backed project notes (`memory/projects/<project>/...`) belong to that
            // registered project's scope; if Claude Code's local folder holds the same file
            // name (e.g. symlinked by mxtp or freshly imported), skip the duplicate.
            let page_scope = if kept_by.is_none()
                && *scope == Scope::Global
                && let Some(rest) = in_repo.strip_prefix("memory/projects/")
                && let Some((proj, _)) = rest.split_once('/')
                && let Some(p) = self
                    .sources
                    .projects
                    .iter()
                    .find(|p| p.name.as_str() == proj)
            {
                Scope::Project(p.name.clone())
            } else {
                scope.clone()
            };
            if kept_by.is_some()
                && let Scope::Project(proj) = &page_scope
            {
                let store_rel = format!("memory/projects/{proj}/{rel}");
                if self
                    .catalog
                    .memory
                    .iter()
                    .any(|m| m.in_store() && m.scope == page_scope && m.file == store_rel)
                {
                    continue;
                }
            }
            let Some(text) = self.read_text(root_dir, &shown, &in_repo) else {
                continue;
            };
            let (fm, body): (MemoryFrontmatter, String) = self.parse_front(&shown, &text);
            // Pages link by their frontmatter name, which may differ from the file name
            // (host pages are often prefixed with the host).
            let name = fm
                .name
                .clone()
                .filter(|n| !n.trim().is_empty())
                .unwrap_or_else(|| stem.rsplit('/').next().unwrap_or(stem).to_owned());
            let mut page = MemoryPage::new(name, self.sources.display(&shown), fm, &body);
            page.scope = page_scope;
            page.kept_by = kept_by;
            page.file = in_repo;
            let start = self.jobs.len();
            self.scan_later(&text, Format::Markdown, None);
            self.ranges.memory.push(start..self.jobs.len());
            self.catalog.memory.push(page);
        }
    }

    /// `<knowledge>/mcp.toml`: valid servers into the catalog, everything else a problem.
    fn load_mcp(&mut self, dir: &Dir, root: &Path) {
        let shown = root.join(mixtape_core::catalog::MCP_FILE);
        let Read::Text(text) = self.try_read(dir, &shown, mixtape_core::catalog::MCP_FILE) else {
            return;
        };
        match crate::mcp::parse_mcp(&text) {
            Ok(list) => {
                for (name, message) in list.problems {
                    self.problem(&shown, format!("server {name} skipped: {message}"));
                }
                self.catalog.mcp_servers = list.servers;
                self.catalog.mcp_gateway = list.gateway;
                self.catalog.mcp_gateway_mode = list.gateway_mode;
            }
            Err(e) => self.problem(&shown, format!("mcp.toml isn't valid: {e}")),
        }
    }

    fn load_hooks(&mut self, dir: &Dir, root: &Path, rel: &str, scope: &Scope) {
        let Some(hooks) = self.open_sub(dir, root, rel) else {
            return;
        };
        let base = root.join(rel);
        for (name, kind) in self.list(&hooks, &base) {
            let shown = base.join(&name);
            if kind != EntryKind::Dir {
                if kind == EntryKind::Symlink {
                    self.problem(
                        &shown,
                        "is a symlink; Mixtape doesn't follow links in the store",
                    );
                }
                continue;
            }
            let Ok(slug) = Slug::new(name.clone()) else {
                self.problem(
                    &shown,
                    "hook folder name must be lowercase a-z, 0-9 and hyphens",
                );
                continue;
            };
            let Some(folder) = self.open_sub(&hooks, &base, &name) else {
                continue;
            };
            let manifest_path = shown.join("hook.toml");
            let text = match self.try_read(
                dir,
                &manifest_path,
                &join(rel, &format!("{name}/hook.toml")),
            ) {
                Read::Text(text) => text,
                Read::Missing => {
                    self.problem(&shown, "folder has no hook.toml");
                    continue;
                }
                Read::Failed => continue,
            };
            let manifest = match toml::from_str::<HookManifest>(&text) {
                Ok(m) => m,
                Err(e) => {
                    self.problem(&manifest_path, format!("hook.toml isn't valid: {e}"));
                    continue;
                }
            };
            let plain_name = !manifest.run.is_empty()
                && !manifest.run.contains(['/', '\\'])
                && !manifest.run.starts_with('.');
            if !plain_name {
                self.problem(
                    &manifest_path,
                    "`run` must name a file in the hook's own folder",
                );
            }
            let script_present =
                plain_name && folder.metadata(&manifest.run).is_ok_and(|m| m.is_file());
            if plain_name && !script_present {
                self.problem(
                    &manifest_path,
                    format!("script {:?} is missing", manifest.run),
                );
            }
            let script_line = if script_present {
                wrapper_line(&folder, &manifest.run)
            } else {
                None
            };
            let start = self.jobs.len();
            self.scan_later(&text, Format::Code, Some("hook.toml"));
            let mut script_preview = None;
            if script_present {
                let script = join(rel, &format!("{name}/{}", manifest.run));
                if let Some(body) = self.read_text(dir, &shown.join(&manifest.run), &script) {
                    script_preview = bounded_script_preview(&body);
                    self.jobs.push(Job::Text {
                        text: body,
                        format: Format::Code,
                        file: Some(manifest.run.clone()),
                    });
                }
            }
            self.ranges.hooks.push(start..self.jobs.len());
            self.catalog.hooks.push(HookDef {
                name: slug,
                scope: scope.clone(),
                manifest,
                path: self.sources.display(&manifest_path),
                script_present,
                script_line,
                script_preview,
                flags: Vec::new(),
            });
        }
    }

    /// Lists a folder's visible entries, sorted, without following symlinks.
    fn list(&mut self, dir: &Dir, shown: &Path) -> Vec<(String, EntryKind)> {
        let entries = match dir.entries() {
            Ok(e) => e,
            Err(e) => {
                self.problem(shown, format!("can't list: {}", describe(&e)));
                return Vec::new();
            }
        };
        let mut out: Vec<(String, EntryKind)> = entries
            .flatten()
            .filter_map(|entry| {
                let name = entry.file_name().into_string().ok()?;
                if name.starts_with('.') {
                    return None;
                }
                let ft = entry.file_type().ok()?;
                let kind = if ft.is_symlink() {
                    EntryKind::Symlink
                } else if ft.is_dir() {
                    EntryKind::Dir
                } else {
                    EntryKind::File
                };
                Some((name, kind))
            })
            .collect();
        out.sort();
        out
    }

    /// Collects regular files under `dir`, as paths relative to where the walk began, at
    /// most `limit`; with `md_links`, also links named `*.md`, so the read that follows
    /// decides about them (it follows a link and flags one to a hidden file).
    fn walk(
        &mut self,
        dir: &Dir,
        shown: &Path,
        prefix: &str,
        depth: usize,
        (limit, md_links): (usize, bool),
        out: &mut Vec<String>,
    ) {
        for (name, kind) in self.list(dir, shown) {
            if out.len() >= limit {
                return;
            }
            let rel = if prefix.is_empty() {
                name.clone()
            } else {
                format!("{prefix}/{name}")
            };
            match kind {
                EntryKind::File => out.push(rel),
                EntryKind::Symlink
                    if md_links && Path::new(&name).extension().is_some_and(|e| e == "md") =>
                {
                    out.push(rel);
                }
                EntryKind::Dir if depth + 1 < MAX_DEPTH => {
                    let sub_shown: PathBuf = shown.join(&name);
                    if let Some(sub) = self.open_sub(dir, shown, &name) {
                        self.walk(&sub, &sub_shown, &rel, depth + 1, (limit, md_links), out);
                    }
                }
                EntryKind::Dir | EntryKind::Symlink => {}
            }
        }
    }
}

/// Whether a file starts as UTF-8 text (a character cut at the end of the sample is fine).
fn looks_like_text(dir: &Dir, rel: &str) -> bool {
    let mut head = Vec::new();
    if dir
        .open(rel)
        .and_then(|f| f.take(4096).read_to_end(&mut head))
        .is_err()
    {
        return false;
    }
    match std::str::from_utf8(&head) {
        Ok(_) => true,
        Err(e) => e.error_len().is_none(),
    }
}

/// A link inside a repo may point at another tracked file (a skill kept in `docs/`),
/// but not at hidden files such as `.env` or anything under `.git`.
fn hidden_link_target(dir: &Dir, rel: &str) -> Option<String> {
    let is_link = dir
        .symlink_metadata(rel)
        .is_ok_and(|m| m.file_type().is_symlink());
    if !is_link {
        return None;
    }
    let target = dir.read_link(rel).ok()?;
    let hidden = target.components().any(|c| {
        let part = c.as_os_str().to_string_lossy();
        part.starts_with('.') && part != "." && part != ".."
    });
    hidden.then(|| format!("skipped: links to a hidden file ({})", target.display()))
}

enum Read {
    Text(String),
    Missing,
    Failed,
}

fn join(base: &str, rest: &str) -> String {
    if base == "." {
        rest.to_owned()
    } else {
        format!("{base}/{rest}")
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum EntryKind {
    Dir,
    File,
    Symlink,
}

fn describe(e: &io::Error) -> String {
    let text = e.to_string();
    if text.contains("outside of the filesystem") || e.kind() == io::ErrorKind::PermissionDenied {
        "it points outside the repo or isn't allowed".to_owned()
    } else {
        text
    }
}

/// The memory folder's path relative to the root it was opened from, or `.`.
fn rel_base<'a>(base: &'a Path, root: &Path) -> &'a Path {
    base.strip_prefix(root).unwrap_or(base)
}

fn rel_dir(p: &Path) -> &str {
    match p.to_str() {
        Some("") | None => ".",
        Some(s) => s,
    }
}

/// Bounded read-only preview of a hook script (at most 24 lines / 2048 chars).
fn bounded_script_preview(body: &str) -> Option<String> {
    const MAX_LINES: usize = 24;
    const MAX_CHARS: usize = 2048;
    let trimmed = body.trim_end_matches(['\n', '\r']);
    if trimmed.is_empty() {
        return None;
    }
    let mut out = String::new();
    let mut truncated = false;
    for (idx, line) in trimmed.lines().enumerate() {
        if idx >= MAX_LINES {
            truncated = true;
            break;
        }
        if idx > 0 {
            out.push('\n');
        }
        let rem = MAX_CHARS.saturating_sub(out.chars().count());
        if rem == 0 {
            truncated = true;
            break;
        }
        if line.chars().count() > rem {
            out.extend(line.chars().take(rem));
            truncated = true;
            break;
        }
        out.push_str(line);
    }
    if truncated {
        out.push_str("\n…");
    }
    Some(out)
}

/// The one command a hook's script runs, when the script is a small regular file that only
/// wraps a command. Quiet: a script that can't be read this way is simply not a wrapper.
fn wrapper_line(folder: &Dir, run: &str) -> Option<String> {
    const MAX_WRAPPER: u64 = 64 * 1024;
    let meta = folder.symlink_metadata(run).ok()?;
    if !meta.is_file() || meta.len() > MAX_WRAPPER {
        return None;
    }
    let mut text = String::new();
    folder
        .open(run)
        .ok()?
        .take(MAX_WRAPPER)
        .read_to_string(&mut text)
        .ok()?;
    mixtape_core::catalog::hook_command::wrapper_line(&text).map(str::to_owned)
}
