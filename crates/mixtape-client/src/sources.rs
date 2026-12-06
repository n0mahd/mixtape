//! Local copies of a release's sources, at `<sources>/<key>`, each checked out only once
//! its tree matches the release. A copy gets a tree it lacks from the hub first, as a git
//! pack of that tree alone, and from the source's git remote when the hub can't serve it
//! and the update names one (decision 00XX). The hub and the remotes are untrusted
//! storage; the pinned tree is what counts. A copy's files are read-only between checkouts
//! (`mixtape_git::Repo::checkout_detached`), and anything changed or added in one on this
//! machine is kept ([`crate::keep`]) before the copy is reset.

use std::collections::BTreeMap;
use std::fs;
use std::io::Read;
use std::path::{Path, PathBuf};

use std::os::unix::fs::PermissionsExt as _;

use mixtape_core::release::{Source, SourceId};
use mixtape_fs::library::{MAX_BYTES, read_tree};
use mixtape_git::{Content, LocalChange, MAX_PACK_BYTES, Recovered, Repo, TreeLimits};
use mixtape_verify::{ApplicableRelease, TrustLevel};

use crate::display;
use crate::keep::Keeper;
use crate::warm::Warm;

/// The folder name of a source's local copy.
#[must_use]
pub fn key(id: &SourceId) -> String {
    id.key()
}

fn label(id: &SourceId) -> String {
    match id {
        SourceId::Knowledge => "the knowledge repo".to_owned(),
        SourceId::PublicSkills => "the public skills repo".to_owned(),
        SourceId::Project(slug) => format!("project {slug}"),
    }
}

/// Skills, instructions and hooks come from these; the others are fetched for later.
fn feeds_home(id: &SourceId) -> bool {
    matches!(id, SourceId::Knowledge | SourceId::PublicSkills)
}

/// Where a run gets a pinned tree its copy lacks: the hub that sent the update. Shared by
/// the threads that fetch several copies at once.
pub trait Hub: Sync {
    /// A git pack holding the tree `commit` pins for the source named `key`, as the hub
    /// streams it.
    ///
    /// # Errors
    /// The hub is unreachable or refused, in words.
    fn tree(&self, key: &str, commit: &str) -> Result<Box<dyn Read>, String>;

    /// [`Hub::tree`] for a copy that already holds the tree `have`, so the hub may send only
    /// what it lacks. What comes is checked against the pinned tree all the same, and asked
    /// for again whole when it can't be used. By default, the whole tree.
    ///
    /// # Errors
    /// The hub is unreachable or refused, in words.
    fn tree_having(
        &self,
        key: &str,
        commit: &str,
        have: Option<&str>,
    ) -> Result<Box<dyn Read>, String> {
        let _ = have;
        self.tree(key, commit)
    }

    /// Where the Artifacts mirror reads the hub's Artifacts ([`crate::artifacts::mirror`]).
    /// None (the default): there is no mirror to sync.
    fn artifacts(&self) -> Option<&dyn crate::artifacts::ArtifactSource> {
        None
    }
}

/// No hub to fetch trees from: every tree comes from its remote.
#[derive(Clone, Copy, Debug, Default)]
pub struct NoHub;

impl Hub for NoHub {
    fn tree(&self, _key: &str, _commit: &str) -> Result<Box<dyn Read>, String> {
        Err("no hub to fetch from".to_owned())
    }
}

/// The local copies that are ready to use, and what went wrong with the others.
#[derive(Clone, Debug, Default)]
pub struct Copies {
    pub dirs: BTreeMap<SourceId, PathBuf>,
    pub problems: Vec<String>,
    /// Worth saying: an interrupted run's copy put back, what a dry run would keep.
    pub notes: Vec<String>,
    /// Files changed or added in a copy on this machine, kept before the copy was reset:
    /// each original and where its copy is. Kept even when a later copy refuses.
    pub kept: Vec<(PathBuf, PathBuf)>,
    /// Why the update can't be applied: the knowledge or public skills copy couldn't be
    /// fetched, checked or brought to its commit.
    pub refused: Option<String>,
}

/// The commit to check out when the copy already holds the pinned tree: the pinned
/// commit itself when it came from the remote, else a fixed commit of that tree. None
/// when the tree isn't here yet. Reads only, unless the fixed commit must be written.
fn already_here(repo: &Repo, source: &Source) -> Result<Option<String>, String> {
    let fail = |e: mixtape_git::GitError| format!("couldn't read {}: {e}", label(&source.id));
    let (commit, tree) = (source.commit.as_str(), source.tree.as_str());
    if repo.has_commit(commit) {
        let got = repo.tree_of(commit).map_err(fail)?;
        if got != tree {
            return Err(format!(
                "{} at commit {commit} has tree {got}, but the update pins {tree}; not using it",
                label(&source.id),
            ));
        }
        return Ok(Some(commit.to_owned()));
    }
    // Checked out before, so whole: the usual idle run, in one git call.
    if let Ok((head, head_tree)) = repo.head()
        && head_tree == tree
    {
        return Ok(Some(head));
    }
    if repo.has_tree(tree) {
        return repo.commit_for_tree(tree).map(Some).map_err(fail);
    }
    Ok(None)
}

/// Reads the hub's pack of the pinned tree into an isolated staging repo, verifies its
/// signed tree hash and tree safety checks, and only then moves the verified pack into
/// `repo`. A wrong, oversized or unsafe pack never touches `repo`.
///
/// A copy that already holds a tree it checked out tells the hub (`?have=`), so a hub that
/// can send only the difference may; if what comes can't be checked against the pinned
/// tree on its own, the whole tree is asked for again.
fn from_hub(repo: &Repo, source: &Source, hub: &dyn Hub) -> Result<String, String> {
    let (key, commit) = (source.id.key(), source.commit.as_str());
    let have = repo.applied_tree().ok().flatten();
    let mut pack = hub.tree_having(&key, commit, have.as_deref())?;
    if have.is_some() {
        if let Ok(name) = repo.import_verified_pack_onto(
            &mut *pack,
            source.tree.as_str(),
            MAX_PACK_BYTES,
            TreeLimits::DEFAULT,
        ) {
            return Ok(name);
        }
        drop(pack);
        let mut whole = hub.tree(&key, commit)?;
        return repo
            .import_verified_pack_named(
                &mut *whole,
                source.tree.as_str(),
                MAX_PACK_BYTES,
                TreeLimits::DEFAULT,
            )
            .map_err(|e| e.to_string());
    }
    repo.import_verified_pack_named(
        &mut *pack,
        source.tree.as_str(),
        MAX_PACK_BYTES,
        TreeLimits::DEFAULT,
    )
    .map_err(|e| e.to_string())
}

/// A copy fetched and checked: its repo, the commit to check out, and the hub pack it got.
type Fetched = Result<(Repo, String, Option<String>), String>;

/// At most this many copies are fetched at once.
const PARALLEL: usize = 4;

/// [`fetch_and_check`] for each of `todo`, several at once, in `todo`'s order. Each copy is
/// its own repo; nothing is checked out here.
fn fetch_all(todo: &[(&Source, PathBuf)], hub: &dyn Hub) -> Vec<Fetched> {
    if todo.len() < 2 {
        return todo
            .iter()
            .map(|(source, dir)| fetch_and_check(source, dir, hub))
            .collect();
    }
    std::thread::scope(|scope| {
        let mut out = Vec::with_capacity(todo.len());
        for chunk in todo.chunks(PARALLEL) {
            let fetching: Vec<_> = chunk
                .iter()
                .map(|(source, dir)| scope.spawn(move || fetch_and_check(source, dir, hub)))
                .collect();
            out.extend(fetching.into_iter().map(|f| {
                f.join()
                    .unwrap_or_else(|_| Err("fetching it stopped part way".to_owned()))
            }));
        }
        out
    })
}

/// Makes sure the copy holds the pinned tree, fetching it only when it doesn't: from the
/// hub, else from the remote. Returns the commit to check out and the hub pack name (if a
/// fresh pack was imported from the hub, so a later scope refusal can drop it).
fn fetch_and_check(
    source: &Source,
    dir: &Path,
    hub: &dyn Hub,
) -> Result<(Repo, String, Option<String>), String> {
    let name = label(&source.id);
    let repo = Repo::init_or_open(dir).map_err(|e| match e {
        // Part of it was removed by hand (its folders are read-only, so `rm -rf` alone
        // stops half way): say how to finish, and the next run fetches it again.
        mixtape_git::GitError::NotARepo(_) if dir.exists() => format!(
            "the local copy of {name} at {} is only partly there; finish removing it with \
             `chmod -R u+w {d} && rm -rf {d}` and the next run fetches it again",
            dir.display(),
            d = dir.display()
        ),
        e => format!("couldn't open {name}'s copy: {e}"),
    })?;
    if let Some(commit) = already_here(&repo, source)? {
        return Ok((repo, commit, None));
    }
    let hub_failed = match from_hub(&repo, source, hub) {
        Ok(pack_name) => {
            let commit = already_here(&repo, source)?
                .ok_or_else(|| format!("{name} from the hub can't be read back"))?;
            return Ok((repo, commit, Some(pack_name)));
        }
        Err(e) => e,
    };
    let Some(remote) = source.remote.as_deref() else {
        return Err(format!(
            "couldn't fetch {name} from the hub ({hub_failed}), and the update names no remote for it; not using it"
        ));
    };
    let fail = |e: mixtape_git::GitError| {
        format!("couldn't fetch {name} from the hub ({hub_failed}) or from its remote: {e}")
    };
    repo.set_origin(remote).map_err(fail)?;
    repo.fetch_commit(source.commit.as_str()).map_err(fail)?;
    let commit = already_here(&repo, source)?.ok_or_else(|| {
        format!(
            "couldn't fetch {name} from the hub ({hub_failed}) or from its remote: it doesn't have commit {}",
            source.commit.as_str()
        )
    })?;
    // The same check a hub pack passes before it is used: within the limits, plain files
    // and links that stay inside, no paths that clash on a case-insensitive disk.
    repo.validate_tree(source.tree.as_str(), TreeLimits::DEFAULT)
        .map_err(|e| format!("{name} from its remote isn't safe to check out: {e}"))?;
    Ok((repo, commit, None))
}

/// Keeps every [`LocalChange`] of the copy at `dir` through `keeper`, under its path in
/// the copy, before the checkout removes the old tree. Anything a copy can't carry (a
/// link, a file over the library limits, an entry that vanished) refuses, naming it, so
/// nothing is reset.
fn keep_changes(
    dir: &Path,
    changes: &[LocalChange],
    keeper: &Keeper,
) -> Result<Vec<(PathBuf, PathBuf)>, String> {
    let home = keeper.home();
    let mut kept = Vec::new();
    for change in changes {
        let original = dir.join(&change.path);
        let shown = display(home, &original);
        let copy = match &change.content {
            Content::InGit {
                bytes, executable, ..
            } => keeper.file(&original, bytes, *executable),
            Content::OnDisk(at) => match fs::symlink_metadata(at) {
                Ok(m) if m.is_file() => read_bounded(at).and_then(|bytes| {
                    keeper.file(&original, &bytes, m.permissions().mode() & 0o111 != 0)
                }),
                Ok(m) if m.is_dir() => read_tree(at)
                    .map_err(|e| e.to_string())
                    .and_then(|tree| keeper.folder(&original, &tree)),
                Ok(_) => {
                    let folder = original
                        .parent()
                        .map_or_else(String::new, |p| display(home, p));
                    return Err(format!(
                        "{shown} is a link or a special file, which mixtaped can't keep a copy \
                         of: remove it (`chmod u+w {folder} && rm {shown}`) and the next run \
                         updates the copy (Mixtape's copies are read-only, so nothing should be \
                         installed in them)"
                    ));
                }
                Err(e) => Err(format!("it was listed but can't be read ({e})")),
            },
        }
        .map_err(|e| format!("{shown} couldn't be kept ({e}); move it out of Mixtape's copy to let mixtaped update it"))?;
        kept.push((original, copy));
    }
    Ok(kept)
}

fn read_bounded(path: &Path) -> Result<Vec<u8>, String> {
    let m = fs::symlink_metadata(path).map_err(|e| format!("it can't be read ({e})"))?;
    if m.len() > MAX_BYTES {
        return Err("it is too big to keep a copy of".to_owned());
    }
    fs::read(path).map_err(|e| format!("it can't be read ({e})"))
}

/// Checks out a fetched copy at `commit`, keeping first whatever was changed or added in
/// it on this machine.
fn check_out(
    source: &Source,
    repo: &Repo,
    commit: &str,
    dir: &Path,
    keeper: &Keeper,
    kept: &mut Vec<(PathBuf, PathBuf)>,
) -> Result<(), String> {
    repo.checkout_detached(commit, |changes| {
        kept.extend(keep_changes(dir, changes, keeper)?);
        Ok(())
    })
    .map_err(|e| format!("couldn't check out {}: {e}", label(&source.id)))
}

/// What putting back interrupted updates found, for the pass.
#[derive(Debug, Default)]
pub struct Recovery {
    /// Said this pass.
    pub lines: Vec<String>,
    /// Sent to the hub with every report while it lasts (said once, the first time).
    pub standing: Vec<String>,
    /// Saves an interrupted checkout's new tree held, kept: each original and its copy.
    pub kept: Vec<(PathBuf, PathBuf)>,
}

/// Puts back every copy an interrupted update left aside in `sources_dir`
/// (`.<key>.mixtape-<pid>-<n>`), before anything else in a pass, whether or not the hub can
/// be reached, keeping through `keeper` whatever an unfinished new tree held. An old tree
/// left for the owner is reported with every report and said once: a marker beside it
/// (`<tree>.reported`) records that it was, and goes when the tree does.
#[must_use]
pub fn recover_all(sources_dir: &Path, keeper: &Keeper) -> Recovery {
    let mut out = Recovery::default();
    let mut keys = std::collections::BTreeSet::new();
    for entry in fs::read_dir(sources_dir).into_iter().flatten().flatten() {
        let name = entry.file_name();
        let name = name.to_string_lossy();
        let Some(rest) = name.strip_prefix('.') else {
            continue;
        };
        if let Some(tree) = rest
            .strip_suffix(".reported")
            .map(|t| sources_dir.join(format!(".{t}")))
        {
            if fs::symlink_metadata(&tree).is_err() {
                let _ = fs::remove_file(entry.path());
            }
            continue;
        }
        if let Some((key, _)) = rest.rsplit_once(".mixtape-") {
            keys.insert(key.to_owned());
        }
    }
    for key in keys {
        let dir = sources_dir.join(&key);
        let found = Repo::recover(&dir, |changes| {
            out.kept.extend(keep_changes(&dir, changes, keeper)?);
            Ok(())
        });
        for r in found {
            match r {
                Recovered::PutBack(_) => out.lines.push(format!(
                    "put back Mixtape's copy {} that an interrupted update had moved aside",
                    dir.display()
                )),
                Recovered::Undone(_) => out.lines.push(format!(
                    "undid an interrupted update of Mixtape's copy {}; it is as it was before",
                    dir.display()
                )),
                Recovered::Left(tree) => standing(
                    &mut out,
                    &tree,
                    &format!(
                        "an interrupted update left Mixtape's old copy at '{t}'. What it held was \
                         kept, but something may have been saved there since: look, then remove \
                         it with `chmod -R u+w '{t}' && rm -rf '{t}'`",
                        t = tree.display()
                    ),
                ),
                Recovered::Unkept(tree) => standing(
                    &mut out,
                    &tree,
                    &format!(
                        "an update that failed left a new copy at '{t}' holding something saved \
                         there that mixtaped couldn't keep: look, keep what you need, then remove it \
                         with `chmod -R u+w '{t}' && rm -rf '{t}'`",
                        t = tree.display()
                    ),
                ),
                Recovered::Failed(tree, why) => standing(
                    &mut out,
                    &tree,
                    &format!(
                        "an interrupted update left Mixtape's copy at '{t}', and it couldn't be put \
                         back ({why}). Look, then remove it with `chmod -R u+w '{t}' && rm -rf '{t}'`",
                        t = tree.display()
                    ),
                ),
            }
        }
    }
    out
}

/// Reports `what` about the tree at `tree` with every report, and says it the first time.
fn standing(out: &mut Recovery, tree: &Path, what: &str) {
    let mut marker = tree.as_os_str().to_owned();
    marker.push(".reported");
    let marker = PathBuf::from(marker);
    if fs::symlink_metadata(&marker).is_err() {
        out.lines.push(what.to_owned());
        let _ = fs::write(&marker, "");
    }
    out.standing.push(what.to_owned());
}

/// Fetches every source and checks its tree before checking any of them out, so a
/// release whose knowledge or public skills don't match leaves every copy as it was.
/// A copy already at its pinned tree downloads nothing.
/// Whatever was changed or added in a copy is kept through `keeper` before that copy is
/// reset ([`Copies::kept`]); if it can't be, the copy stays as it is. When the knowledge
/// or public skills copy can't be used, [`Copies::refused`] says why and the update must
/// not be applied; what was kept on the way is still listed.
///
/// It takes only an [`ApplicableRelease`], so nothing fetches or checks out an update whose
/// signature wasn't checked. A plain [`SignedRelease`](mixtape_core::release::SignedRelease)
/// doesn't compile here:
///
/// ```compile_fail
/// # use mixtape_core::release::SignedRelease;
/// fn apply_unchecked(
///     signed: &SignedRelease,
///     dir: &std::path::Path,
///     hub: &dyn mixtape_client::sources::Hub,
///     keeper: &mixtape_client::keep::Keeper,
/// ) {
///     let _ = mixtape_client::sources::sync(signed, dir, hub, keeper);
/// }
/// ```
///
/// and nor does a bare [`Manifest`](mixtape_core::release::Manifest):
///
/// ```compile_fail
/// # use mixtape_core::release::Manifest;
/// fn apply_unchecked(
///     manifest: &Manifest,
///     dir: &std::path::Path,
///     hub: &dyn mixtape_client::sources::Hub,
///     keeper: &mixtape_client::keep::Keeper,
/// ) {
///     let _ = mixtape_client::sources::sync(manifest, dir, hub, keeper);
/// }
/// ```
///
/// What compiles is the output of the check:
///
/// ```no_run
/// # use mixtape_core::release::SignedRelease;
/// fn apply(
///     signed: &SignedRelease,
///     state: &mixtape_client::config::State,
///     dir: &std::path::Path,
///     hub: &dyn mixtape_client::sources::Hub,
///     keeper: &mixtape_client::keep::Keeper,
/// ) {
///     if let Ok(checked) = mixtape_client::release::check(signed, state, "https://hub.example") {
///         let _ = mixtape_client::sources::sync(&checked.release, dir, hub, keeper);
///     }
/// }
/// ```
#[must_use]
pub fn sync(
    release: &ApplicableRelease,
    sources_dir: &Path,
    hub: &dyn Hub,
    keeper: &Keeper,
) -> Copies {
    sync_with(release, sources_dir, hub, keeper, &mut Warm::cold(), false)
}

/// [`sync`] for a pass that remembers between passes ([`Warm`], `mixtaped daemon`).
///
/// `applied_before`: this very update (the digest of the last one applied, not newer) was
/// applied here before, so its delegated scope was checked then and isn't again. For such
/// an update, a copy `warm` remembers as checked in full, whose stamp hasn't changed in any
/// way since, is used as it is without running git ([`Warm`] says what counts); every
/// other copy is fetched, checked and checked out as [`sync`] does, and remembered when it
/// stood still throughout. The copies that need fetching are fetched several at once; they
/// are checked out one by one, only once every one is in hand.
#[must_use]
pub fn sync_with(
    release: &ApplicableRelease,
    sources_dir: &Path,
    hub: &dyn Hub,
    keeper: &Keeper,
    warm: &mut Warm,
    applied_before: bool,
) -> Copies {
    let manifest = release.manifest();
    let digest = release.digest_hex();
    let mut copies = Copies::default();
    let mut todo = Vec::new();
    for source in &manifest.sources {
        let dir = sources_dir.join(key(&source.id));
        if applied_before
            && warm.copy_unchanged(&key(&source.id), &dir, &digest, source.tree.as_str())
        {
            copies.dirs.insert(source.id.clone(), dir);
        } else {
            todo.push((source, dir));
        }
    }
    let mut ready = Vec::new();
    let mut refused = None;
    for ((source, dir), fetched) in todo.iter().zip(fetch_all(&todo, hub)) {
        match fetched {
            Ok((repo, commit, pack)) => ready.push((*source, repo, commit, dir.clone(), pack)),
            Err(e) if feeds_home(&source.id) => {
                refused.get_or_insert(e);
            }
            // Said only when no earlier copy refused the update, as when fetched one by one.
            Err(e) if refused.is_none() => copies.problems.push(e),
            Err(_) => {}
        }
    }
    let drop_packs = |ready: &[(&Source, Repo, String, PathBuf, Option<String>)]| {
        for (_, repo, _, _, pack) in ready {
            if let Some(p) = pack {
                let _ = repo.drop_pack(p);
            }
        }
    };
    if let Some(e) = refused {
        drop_packs(&ready);
        for (source, _) in &todo {
            warm.forget_copy(&key(&source.id));
        }
        copies.dirs.clear();
        copies.refused = Some(e);
        return copies;
    }
    // Cryptographic routine-only scope enforcement BEFORE touching any working tree,
    // sealing any copy, or updating refs/mixtape/applied. An update applied here before
    // passed it then, against the same trees.
    if !applied_before
        && matches!(release.trust_level(), TrustLevel::Delegated { scope, .. } if crate::scope::checks_trees(scope))
    {
        let public_copy = ready
            .iter()
            .find(|(s, ..)| s.id == SourceId::PublicSkills)
            .map(|(_, r, ..)| r);
        let applied = public_copy.and_then(|r| r.applied_tree().ok().flatten());
        let public = crate::scope::public_trees(manifest, public_copy.zip(applied.as_deref()));
        for (source, repo, _, _, _) in &ready {
            if let Err(reason) = crate::scope::check_source_tree(repo, source, public) {
                drop_packs(&ready);
                copies.dirs.clear();
                copies.refused = Some(reason);
                return copies;
            }
        }
    }
    for (source, repo, commit, dir, _) in ready {
        let k = key(&source.id);
        let before = warm.before_check(&dir);
        match check_out(source, &repo, &commit, &dir, keeper, &mut copies.kept) {
            Ok(()) => {
                warm.checked(&k, &dir, before, (&digest, &commit, source.tree.as_str()));
                copies.dirs.insert(source.id.clone(), dir);
            }
            Err(e) if feeds_home(&source.id) => {
                warm.forget_copy(&k);
                copies.refused = Some(e);
                return copies;
            }
            Err(e) => {
                warm.forget_copy(&k);
                copies.problems.push(e);
            }
        }
    }
    copies
}

/// For a dry run: the copies as they stand. A copy that skills, instructions and hooks
/// come from and that isn't here yet is fetched and checked out first (it is Mixtape's own,
/// and no agent reads it before a real run links it), so the plan is the whole first run.
/// Notes each copy that isn't at the release's tree yet, each fetched, and what a real
/// run would keep from each before updating it.
#[must_use]
pub fn existing(
    release: &ApplicableRelease,
    sources_dir: &Path,
    hub: &dyn Hub,
    keeper: &Keeper,
) -> (Copies, Vec<String>) {
    let manifest = release.manifest();
    let mut copies = Copies::default();
    let mut notes = Vec::new();
    for source in &manifest.sources {
        let dir = sources_dir.join(key(&source.id));
        if let Ok(repo) = Repo::open(&dir) {
            if repo.head().map(|(_, t)| t).ok().as_deref() != Some(source.tree.as_str()) {
                notes.push(format!(
                    "the local copy of {} isn't at this update's commit yet; this plan uses it as it stands",
                    label(&source.id)
                ));
            }
            if let Ok(changes) = repo.local_changes(Some(source.commit.as_str()))
                && !changes.is_empty()
            {
                let names: Vec<String> = changes
                    .iter()
                    .map(|c| c.path.to_string_lossy().into_owned())
                    .collect();
                notes.push(format!(
                    "would keep {} edited on this machine in Mixtape's copy of {} before updating it: {}",
                    if names.len() == 1 { "1 file".to_owned() } else { format!("{} files", names.len()) },
                    label(&source.id),
                    names.join(", ")
                ));
            }
            copies.dirs.insert(source.id.clone(), dir);
            continue;
        }
        if !feeds_home(&source.id) || dir.join(".git").exists() {
            notes.push(format!(
                "{} has no local copy yet; a real run fetches it first",
                label(&source.id)
            ));
            continue;
        }
        let fetched = fetch_and_check(source, &dir, hub).and_then(|(repo, commit, pack)| {
            if matches!(release.trust_level(), TrustLevel::Delegated { scope, .. } if crate::scope::checks_trees(scope))
                // A dry run fetches one copy at a time, so the public skills repo can't be
                // read alongside: no global skill may be turned on through this one.
                && let Err(reason) = crate::scope::check_source_tree(
                    &repo,
                    source,
                    mixtape_fs::review::PublicSkillsTrees::Unknown,
                )
            {
                if let Some(p) = pack {
                    let _ = repo.drop_pack(&p);
                }
                return Err(reason);
            }
            check_out(source, &repo, &commit, &dir, keeper, &mut copies.kept)
        });
        match fetched {
            Ok(()) => {
                notes.push(format!(
                    "fetched {} to plan from; agents use it only once a real run links it",
                    label(&source.id)
                ));
                copies.dirs.insert(source.id.clone(), dir);
            }
            Err(e) => copies.problems.push(e),
        }
    }
    (copies, notes)
}
