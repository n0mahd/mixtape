//! Updates (signed releases underneath) on the hub: build a manifest from the sources
//! machines use, keep signed ones, and hand the latest to paired clients. The hub never
//! signs (decisions 0007, 0022).

use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, OnceLock};

use mixtape_core::kernel::TreeHash;
use mixtape_core::release::{
    CLIENT_TARGETS, ClientBuild, CommitId, FORMAT, Manifest, OwnerKey, ProjectRef, SignedRelease,
    Source, SourceId, without_credentials,
};
use mixtape_fs::Sources;
use mixtape_fs::read_cache::{PathKey, ReadCache};
use mixtape_verify::VerifiedRelease;

/// A repo left out of an update, and why.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Skipped {
    pub source: String,
    pub reason: String,
}

/// Builds the next manifest from the sources machines use (Knowledge and public skills).
/// Machines fetch each pinned tree from the hub, and from the repo's remote when the hub
/// can't serve it. A repo with a remote is pinned at HEAD for Knowledge when ahead of its
/// upstream (the hub pushes that exact commit after the passkey tap) and otherwise at its
/// upstream; public skills with a remote are pinned at their upstream, since Mixtape never
/// pushes them. A repo without a remote is pinned at its HEAD and its manifest entry leaves
/// `remote` out. Project repos aren't pinned, because mixtaped doesn't distribute them; each
/// is named with its remote (a user name taken out of http(s) addresses) so machines can find
/// their own checkouts, sorted by name so the signed bytes don't depend on the order projects
/// were registered in. A project whose remote holds a password or token is left out with a
/// reason.
///
/// # Errors
/// A sentence for the owner when a source's remote address holds a password or token:
/// nothing is sent until it's removed.
pub fn build(
    sources: &Sources,
    number: u64,
    hub: &str,
    owner_keys: Vec<OwnerKey>,
    now: u64,
) -> Result<(Manifest, Vec<Skipped>), String> {
    let open = |root: &Path| mixtape_git::Repo::open(root).map_err(|e| e.to_string());
    let read = read_sources(sources, &open);
    build_from(&read, sources, &open, number, hub, owner_keys, now)
}

/// A source repo machines use, opened once and read once ([`mixtape_git::Repo::remote_info`]):
/// what an update pins and pushes, and what checking it reads, all come from here.
#[derive(Clone, Debug)]
pub struct SourceRepo {
    pub id: SourceId,
    pub repo: Result<mixtape_git::Repo, String>,
    pub info: Result<mixtape_git::RemoteInfo, String>,
}

impl SourceRepo {
    /// The repo and what was read, when both worked.
    #[must_use]
    pub fn read(&self) -> Option<(&mixtape_git::Repo, &mixtape_git::RemoteInfo)> {
        Some((self.repo.as_ref().ok()?, self.info.as_ref().ok()?))
    }
}

/// Opens Knowledge and public skills with `open` (each with an object session for the
/// checks that follow) and reads where each branch and its remote are.
pub fn read_sources(
    sources: &Sources,
    open: &dyn Fn(&Path) -> Result<mixtape_git::Repo, String>,
) -> Vec<SourceRepo> {
    let mut roots: Vec<(SourceId, &Path)> = vec![(SourceId::Knowledge, &sources.knowledge)];
    if let Some(p) = &sources.public_skills {
        roots.push((SourceId::PublicSkills, p));
    }
    roots
        .into_iter()
        .map(|(id, root)| {
            let repo = open(root).map(|r| r.with_objects());
            let info = repo
                .as_ref()
                .map_err(Clone::clone)
                .and_then(|r| r.remote_info().map_err(|e| e.to_string()));
            SourceRepo { id, repo, info }
        })
        .collect()
}

/// [`build`] from repos already read ([`read_sources`]); project repos are opened with
/// `open`.
///
/// # Errors
/// As [`build`].
pub fn build_from(
    read: &[SourceRepo],
    sources: &Sources,
    open: &dyn Fn(&Path) -> Result<mixtape_git::Repo, String>,
    number: u64,
    hub: &str,
    owner_keys: Vec<OwnerKey>,
    now: u64,
) -> Result<(Manifest, Vec<Skipped>), String> {
    let mut pinned = Vec::new();
    let mut skipped = Vec::new();
    for source in read {
        let id = source.id.clone();
        let pinning = source
            .info
            .as_ref()
            .map_err(Clone::clone)
            .and_then(|info| pin(info, id == SourceId::Knowledge));
        match pinning {
            Ok((remote, commit, tree)) => {
                let remote = match remote {
                    None => None,
                    Some(r) => Some(without_credentials(&r).ok_or_else(|| {
                        format!(
                            "Your {} repo's address contains a password or token. Remove it from the remote URL, then send again.",
                            label(&id).to_lowercase()
                        )
                    })?),
                };
                pinned.push(Source {
                    id,
                    remote,
                    commit,
                    tree,
                });
            }
            Err(reason) => skipped.push(Skipped {
                source: label(&id),
                reason,
            }),
        }
    }
    let mut projects: Vec<ProjectRef> = Vec::new();
    for p in &sources.projects {
        match project_remote(&p.root, open) {
            Ok(remote) => projects.push(ProjectRef {
                name: p.name.clone(),
                remote,
            }),
            Err(reason) => skipped.push(Skipped {
                source: p.name.to_string(),
                reason,
            }),
        }
    }
    projects.sort();
    projects.dedup_by(|a, b| a.name == b.name);
    let manifest = Manifest {
        format: FORMAT,
        number,
        created: now,
        hub: hub.to_owned(),
        sources: pinned,
        owner_keys,
        projects,
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    };
    Ok((manifest, skipped))
}

/// The mixtaped builds in the hub's `dist` folder (`mixtaped-<target>`), by target with
/// their SHA-256: what an update the owner's passkey signs names for machines to run
/// (decision "Signed self-updating mixtaped"). Only owner-signed updates take them from here;
/// a delegated one carries the last signed update's forward. Every file is hashed afresh:
/// what an update names is never taken from a memo (pages use [`client_builds_shown`]).
#[must_use]
pub fn client_builds(dist: &Path) -> BTreeMap<String, ClientBuild> {
    builds(dist, |path, _| sha256_file(path).ok())
}

/// [`client_builds`] for a page (the "new builds are ready" line): a file is hashed again
/// only when its stat ([`PathKey`]: device, inode, size, mode, times, and a link's target)
/// changes, and one changed within the racy window of its last hash is always hashed again,
/// so a build replaced in the same clock tick is never missed.
#[must_use]
pub fn client_builds_shown(dist: &Path) -> BTreeMap<String, ClientBuild> {
    type Seen = HashMap<PathBuf, (PathKey, i128, String)>;
    static SEEN: OnceLock<Mutex<Seen>> = OnceLock::new();
    let seen = SEEN.get_or_init(Mutex::default);
    builds(dist, |path, key| {
        let known = seen.lock().ok().and_then(|map| {
            map.get(path)
                .filter(|(k, at, _)| k == key && key.settled_at(*at))
                .map(|(_, _, sha)| sha.clone())
        });
        if known.is_some() {
            return known;
        }
        let at = ReadCache::now();
        let sha = sha256_file(path).ok()?;
        if let Ok(mut map) = seen.lock() {
            map.insert(path.to_path_buf(), (key.clone(), at, sha.clone()));
        }
        Some(sha)
    })
}

/// The build file for `target` in `dist`, preferring `mxtp-<target>` and falling back to
/// the legacy `mixtaped-<target>` name.
#[must_use]
pub fn dist_build_path(dist: &Path, target: &str) -> Option<PathBuf> {
    for prefix in ["mxtp", "mixtaped"] {
        let path = dist.join(format!("{prefix}-{target}"));
        if std::fs::metadata(&path).is_ok_and(|m| m.is_file()) {
            return Some(path);
        }
    }
    None
}

fn builds(
    dist: &Path,
    sha: impl Fn(&Path, &PathKey) -> Option<String>,
) -> BTreeMap<String, ClientBuild> {
    let mut out = BTreeMap::new();
    for target in CLIENT_TARGETS {
        let Some(path) = dist_build_path(dist, target) else {
            continue;
        };
        let Some(key) = PathKey::read(&path) else {
            continue;
        };
        let Some(sha256) = sha(&path, &key) else {
            continue;
        };
        out.insert(
            target.to_owned(),
            ClientBuild {
                sha256,
                version: None,
            },
        );
    }
    out
}

fn sha256_file(path: &Path) -> std::io::Result<String> {
    use sha2::{Digest, Sha256};
    use std::io::Read as _;
    let mut file = std::fs::File::open(path)?;
    let mut hasher = Sha256::new();
    let mut buf = vec![0; 64 * 1024];
    loop {
        let n = file.read(&mut buf)?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    Ok(hasher.finalize().iter().fold(String::new(), |mut s, b| {
        use std::fmt::Write as _;
        let _ = write!(s, "{b:02x}");
        s
    }))
}

/// Targets whose build in `dist` differs from what `signed` names, in words for the owner:
/// "linux-x86_64", or empty when the latest signed update already names them all.
#[must_use]
pub fn builds_to_send(
    dist: &BTreeMap<String, ClientBuild>,
    signed: &BTreeMap<String, ClientBuild>,
) -> Vec<String> {
    CLIENT_TARGETS
        .iter()
        .filter(|t| dist.get(**t).map(|b| &b.sha256) != signed.get(**t).map(|b| &b.sha256))
        .filter(|t| dist.contains_key(**t))
        .map(|t| (*t).to_owned())
        .collect()
}

fn project_remote(
    root: &Path,
    open: &dyn Fn(&Path) -> Result<mixtape_git::Repo, String>,
) -> Result<String, String> {
    let repo = open(root)?;
    let remote = repo
        .remote_url()
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "has no git remote, so machines can't find their checkouts".to_owned())?;
    without_credentials(&remote).ok_or_else(|| {
        "its remote address contains a password or token, so it was left out; remove it from the remote URL".to_owned()
    })
}

/// The name the UI uses for a source.
#[must_use]
pub fn label(id: &SourceId) -> String {
    match id {
        SourceId::Knowledge => "Knowledge".to_owned(),
        SourceId::PublicSkills => "Public skills".to_owned(),
        SourceId::Project(p) => p.to_string(),
    }
}

/// The remote (if any), commit and tree an update pins for a repo read as `info`.
fn pin(
    info: &mixtape_git::RemoteInfo,
    include_unpushed: bool,
) -> Result<(Option<String>, CommitId, TreeHash), String> {
    let remote = info.url.clone();
    let (commit, tree) = if remote.is_some() {
        // Kept as the backup and the way memory comes back: pin upstream, or HEAD when
        // the hub will push it after the passkey tap.
        let upstream = info.upstream.clone().ok_or_else(|| {
            "isn't pushed to its remote yet, so machines can't fetch it".to_owned()
        })?;
        if include_unpushed && info.ahead.unwrap_or(0) > 0 {
            info.head
                .clone()
                .ok_or_else(|| "has no commits yet".to_owned())?
        } else {
            upstream
        }
    } else {
        // No remote: machines fetch from the hub only, so what's committed is what goes.
        info.head
            .clone()
            .ok_or_else(|| "has no commits yet".to_owned())?
    };
    Ok((
        remote,
        CommitId::new(commit).map_err(|e| e.to_string())?,
        TreeHash::new(tree).map_err(|e| e.to_string())?,
    ))
}

/// What a machine says it last applied, asking for an update (`/api/release?applied=`).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Applied {
    /// An older mixtaped, which doesn't say: it gets the newest, as before.
    NotSaid,
    /// Nothing yet (`applied=none`).
    Nothing,
    Number(u64),
}

impl Applied {
    /// Reads the query value; anything unreadable counts as not said.
    #[must_use]
    pub fn parse(value: Option<&str>) -> Self {
        match value {
            None => Self::NotSaid,
            Some("none") => Self::Nothing,
            Some(n) => n.parse().map_or(Self::NotSaid, Self::Number),
        }
    }
}

/// Signed releases, one file each, in the hub's state folder.
#[derive(Clone, Debug)]
pub struct Store {
    dir: PathBuf,
    /// Told the number of each update stored, for machines' wake streams.
    wake: Option<crate::events::Wake>,
}

impl Store {
    #[must_use]
    pub fn new(state_dir: &Path) -> Self {
        Self {
            dir: state_dir.join("releases"),
            wake: None,
        }
    }

    /// The same store, telling `wake` each update it stores, whoever signed it.
    #[must_use]
    pub fn waking(self, wake: crate::events::Wake) -> Self {
        Self {
            wake: Some(wake),
            ..self
        }
    }

    fn path(&self, number: u64) -> PathBuf {
        self.dir.join(format!("{number:08}.json"))
    }

    /// The folder's stat, which changes whenever an update is stored or removed: what a
    /// page's memo of anything read from the releases is keyed by. None when the folder
    /// changed within the racy window, so nothing is kept from a read that might miss it.
    #[must_use]
    pub fn stat_key(&self) -> Option<PathKey> {
        let key = PathKey::read(&self.dir)?;
        key.settled_at(ReadCache::now()).then_some(key)
    }

    /// Release numbers present, ascending.
    #[must_use]
    pub fn numbers(&self) -> Vec<u64> {
        let mut out: Vec<u64> = std::fs::read_dir(&self.dir)
            .into_iter()
            .flatten()
            .flatten()
            .filter_map(|e| e.file_name().to_str()?.strip_suffix(".json")?.parse().ok())
            .collect();
        out.sort_unstable();
        out
    }

    /// The newest release that reads back whole. A file that doesn't parse (a torn write
    /// from before saves were atomic, or a damaged disk) is named in the log and passed
    /// over, so machines still get the newest good update rather than nothing.
    #[must_use]
    pub fn latest(&self) -> Option<SignedRelease> {
        self.newest(|_| true)
    }

    /// The newest release the owner's passkey signed (not background sync's delegation),
    /// passing over unreadable files as [`Store::latest`] does. A machine with nothing
    /// applied, or one behind it, starts from this one (decision "Bootstrap from the
    /// newest owner-signed update").
    #[must_use]
    pub fn latest_owner(&self) -> Option<SignedRelease> {
        self.newest(|r| r.signature.is_some())
    }

    /// The update to hand a machine that says it last applied `applied`. The newest,
    /// unless only background sync's delegation signed it and the machine has nothing
    /// applied or is behind the newest owner-signed update: a delegated update can't be a
    /// machine's first, nor vouch for owner-signed changes it never saw, so it would refuse
    /// it and wait. That machine gets the newest owner-signed update first, and the newest
    /// once that is applied (decision "Bootstrap from the newest owner-signed update").
    /// Nothing is trusted from the machine's word but which update to send; it checks the
    /// signature and its number as always.
    #[must_use]
    pub fn for_machine(&self, applied: Applied) -> Option<SignedRelease> {
        let latest = self.latest()?;
        if latest.signature.is_some() {
            return Some(latest);
        }
        let behind = |owner: &SignedRelease| match applied {
            Applied::NotSaid => false,
            Applied::Nothing => true,
            Applied::Number(n) => n < owner.number,
        };
        Some(self.latest_owner().filter(behind).unwrap_or(latest))
    }

    fn newest(&self, wanted: impl Fn(&SignedRelease) -> bool) -> Option<SignedRelease> {
        self.numbers().into_iter().rev().find_map(|n| {
            let Some(r) = self.get(n) else {
                tracing::error!(
                    "update {n} in the hub's releases folder can't be read; passing over it"
                );
                return None;
            };
            wanted(&r).then_some(r)
        })
    }

    #[must_use]
    pub fn get(&self, number: u64) -> Option<SignedRelease> {
        let bytes = std::fs::read(self.path(number)).ok()?;
        serde_json::from_slice(&bytes).ok()
    }

    /// Saves a signed release. Refuses to replace one: a number is used once. It takes only
    /// a [`VerifiedRelease`], so the hub can't store an update whose signature it didn't
    /// check:
    ///
    /// ```compile_fail
    /// fn store_unchecked(store: &mixtape_web::release::Store, signed: &mixtape_core::release::SignedRelease) {
    ///     let _ = store.save(signed);
    /// }
    /// ```
    ///
    /// Nor can it store what mixtaped may re-apply without a fresh check:
    ///
    /// ```compile_fail
    /// fn store_reapplied(store: &mixtape_web::release::Store, release: &mixtape_verify::ApplicableRelease) {
    ///     let _ = store.save(release);
    /// }
    /// ```
    ///
    /// ```no_run
    /// fn store(store: &mixtape_web::release::Store, release: &mixtape_verify::VerifiedRelease) {
    ///     let _ = store.save(release);
    /// }
    /// ```
    ///
    /// # Errors
    /// If the number is taken or the file can't be written.
    pub fn save(&self, release: &VerifiedRelease) -> Result<(), String> {
        use std::io::Write as _;
        use std::os::unix::fs::{DirBuilderExt as _, OpenOptionsExt as _};
        let release = release.signed();
        std::fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(&self.dir)
            .map_err(|e| e.to_string())?;
        let bytes = serde_json::to_vec_pretty(release).map_err(|e| e.to_string())?;
        // Written whole to a file no reader looks at, then linked in under its number, so
        // a crash leaves either nothing or the whole update there; a link never replaces
        // a number already taken.
        let tmp = self.dir.join(format!(
            ".{:08}.json.{}.{}.tmp",
            release.number,
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_or(0, |d| d.as_nanos())
        ));
        let written = std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&tmp)
            .and_then(|mut f| f.write_all(&bytes).and_then(|()| f.sync_all()));
        let linked = written.and_then(|()| std::fs::hard_link(&tmp, self.path(release.number)));
        let _ = std::fs::remove_file(&tmp);
        linked.map_err(|e| format!("release {} can't be saved: {e}", release.number))?;
        let synced = std::fs::File::open(&self.dir)
            .and_then(|d| d.sync_all())
            .map_err(|e| e.to_string());
        // Stored either way once linked in: machines can fetch it now.
        if let Some(wake) = &self.wake {
            wake.release(release.number);
        }
        synced
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_release_number_is_used_once() {
        let tmp = tempfile::tempdir().unwrap();
        let store = Store::new(tmp.path());
        let origin = "https://hub.example";
        let mut passkey =
            crate::test_passkey::Authenticator::new(7, crate::test_passkey::Kind::Es256, origin);
        let mut release = |n| {
            passkey.verified_release(&Manifest {
                format: FORMAT,
                number: n,
                created: 0,
                hub: origin.to_owned(),
                sources: Vec::new(),
                owner_keys: Vec::new(),
                projects: Vec::new(),
                delegations_not_before: None,
                client_builds: std::collections::BTreeMap::new(),
            })
        };
        assert!(store.latest().is_none());
        store.save(&release(1)).unwrap();
        store.save(&release(2)).unwrap();
        assert!(store.save(&release(2)).is_err());
        assert_eq!(store.numbers(), vec![1, 2]);
        assert_eq!(store.latest().unwrap().number, 2);
    }

    fn verified(passkey: &mut crate::test_passkey::Authenticator, n: u64) -> VerifiedRelease {
        passkey.verified_release(&Manifest {
            format: FORMAT,
            number: n,
            created: 0,
            hub: "https://hub.example".to_owned(),
            sources: Vec::new(),
            owner_keys: Vec::new(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: std::collections::BTreeMap::new(),
        })
    }

    fn passkey() -> crate::test_passkey::Authenticator {
        crate::test_passkey::Authenticator::new(
            7,
            crate::test_passkey::Kind::Es256,
            "https://hub.example",
        )
    }

    #[test]
    fn a_torn_newest_file_falls_back_to_the_newest_good_one() {
        let tmp = tempfile::tempdir().unwrap();
        let store = Store::new(tmp.path());
        let mut passkey = passkey();
        store.save(&verified(&mut passkey, 1)).unwrap();
        // Update 2 cut off half way, as an in-place write could leave it after a crash.
        let whole = serde_json::to_vec_pretty(verified(&mut passkey, 2).signed()).unwrap();
        std::fs::write(store.path(2), &whole[..whole.len() / 2]).unwrap();
        // A leftover temporary file is never taken for an update.
        std::fs::write(store.dir.join(".00000003.json.1.2.tmp"), &whole).unwrap();
        assert_eq!(store.numbers(), vec![1, 2]);
        assert_eq!(
            store.latest().unwrap().number,
            1,
            "not None: machines still get 1"
        );
        assert_eq!(store.latest_owner().unwrap().number, 1);
        // The torn number stays taken: a save never replaces a file under a used number.
        assert!(store.save(&verified(&mut passkey, 2)).is_err());
        store.save(&verified(&mut passkey, 3)).unwrap();
        assert_eq!(store.latest().unwrap().number, 3);
    }

    #[test]
    fn saving_leaves_no_temporary_file_and_keeps_the_file_private() {
        use std::os::unix::fs::PermissionsExt as _;
        let tmp = tempfile::tempdir().unwrap();
        let store = Store::new(tmp.path());
        let mut passkey = passkey();
        let one = verified(&mut passkey, 1);
        store.save(&one).unwrap();
        let names: Vec<String> = std::fs::read_dir(&store.dir)
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        assert_eq!(names, ["00000001.json"]);
        let mode = std::fs::metadata(store.path(1))
            .unwrap()
            .permissions()
            .mode();
        assert_eq!(mode & 0o777, 0o600);
        let back: SignedRelease =
            serde_json::from_slice(&std::fs::read(store.path(1)).unwrap()).unwrap();
        assert_eq!(&back, one.signed());
    }

    #[test]
    fn the_newest_owner_signed_update_is_found_below_delegated_ones() {
        let tmp = tempfile::tempdir().unwrap();
        let store = Store::new(tmp.path());
        let mut passkey = passkey();
        store.save(&verified(&mut passkey, 1)).unwrap();
        store.save(&verified(&mut passkey, 2)).unwrap();
        assert_eq!(store.latest_owner().unwrap().number, 2);
        // Updates 3 and 4 signed by background sync's delegation (the store reads them
        // back without checking; machines check).
        let owner = verified(&mut passkey, 3).signed().clone();
        for n in [3, 4] {
            let delegated = SignedRelease::delegated(
                n,
                owner.manifest.clone(),
                mixtape_core::release::DelegatedSignature {
                    delegation: mixtape_core::release::SignedDelegation {
                        bytes: Vec::new(),
                        signature: owner.signature.clone().unwrap(),
                    },
                    signature: String::new(),
                },
            );
            std::fs::write(store.path(n), serde_json::to_vec(&delegated).unwrap()).unwrap();
        }
        assert_eq!(store.latest().unwrap().number, 4);
        assert_eq!(store.latest_owner().unwrap().number, 2);

        // Who gets which: new or behind machines get 2 first, then 4.
        let to = |applied| store.for_machine(applied).unwrap().number;
        assert_eq!(
            to(Applied::NotSaid),
            4,
            "an older mixtaped gets the newest, as before"
        );
        assert_eq!(
            to(Applied::Nothing),
            2,
            "a new machine starts from the owner's"
        );
        assert_eq!(
            to(Applied::Number(1)),
            2,
            "one behind the owner's catches up first"
        );
        assert_eq!(
            to(Applied::Number(2)),
            4,
            "then takes the delegated ones on top"
        );
        assert_eq!(to(Applied::Number(3)), 4);
        assert_eq!(to(Applied::Number(4)), 4);
        assert_eq!(to(Applied::Number(9)), 4);
        // Once the owner signs the newest, everyone gets it.
        store.save(&verified(&mut passkey, 5)).unwrap();
        assert_eq!(to(Applied::Nothing), 5);
        assert_eq!(to(Applied::Number(1)), 5);
    }

    #[test]
    fn the_applied_query_reads_plainly() {
        assert_eq!(Applied::parse(None), Applied::NotSaid);
        assert_eq!(Applied::parse(Some("none")), Applied::Nothing);
        assert_eq!(Applied::parse(Some("7")), Applied::Number(7));
        assert_eq!(Applied::parse(Some("-1")), Applied::NotSaid);
        assert_eq!(Applied::parse(Some("x")), Applied::NotSaid);
    }

    #[test]
    fn with_no_owner_signed_update_a_new_machine_still_gets_the_newest() {
        let tmp = tempfile::tempdir().unwrap();
        let store = Store::new(tmp.path());
        assert!(store.for_machine(Applied::Nothing).is_none());
    }

    #[test]
    fn the_signed_bytes_are_the_same_whatever_order_projects_were_registered_in() {
        let tmp = tempfile::tempdir().unwrap();
        let mut projects = Vec::new();
        for name in ["zoo", "mixtape", "shop"] {
            let dir = tmp.path().join(name);
            std::fs::create_dir_all(&dir).unwrap();
            let run = |args: &[&str]| {
                let ok = std::process::Command::new("git")
                    .args(args)
                    .current_dir(&dir)
                    .output()
                    .unwrap()
                    .status
                    .success();
                assert!(ok, "git {args:?}");
            };
            run(&["init", "-q"]);
            run(&[
                "remote",
                "add",
                "origin",
                &format!("git@git.example:o/{name}.git"),
            ]);
            projects.push(mixtape_fs::Project {
                name: mixtape_core::kernel::Slug::new(name).unwrap(),
                root: dir,
            });
        }
        let bytes = |projects: Vec<mixtape_fs::Project>| {
            let sources = Sources {
                home: tmp.path().into(),
                knowledge: tmp.path().join("missing"),
                public_skills: None,
                projects,
            };
            serde_json::to_vec(&build(&sources, 7, "https://hub", Vec::new(), 5).unwrap().0)
                .unwrap()
        };
        let one = bytes(projects.clone());
        projects.reverse();
        assert_eq!(bytes(projects), one);
        let m: Manifest = serde_json::from_slice(&one).unwrap();
        let names: Vec<&str> = m.projects.iter().map(|p| p.name.as_str()).collect();
        assert_eq!(names, ["mixtape", "shop", "zoo"]);
    }

    #[test]
    fn remotes_go_out_without_credentials() {
        assert_eq!(
            without_credentials("https://user:token@host/repo.git"),
            None
        );
        assert_eq!(without_credentials("ssh://git:secret@host/repo.git"), None);
        assert_eq!(
            without_credentials("https://token@host/repo.git").as_deref(),
            Some("https://host/repo.git")
        );
        for kept in [
            "https://host/repo.git",
            "ssh://git@host/repo.git",
            "git@github.com:me/repo.git",
            "/srv/git/repo.git",
            "https://host/a@b",
        ] {
            assert_eq!(without_credentials(kept).as_deref(), Some(kept));
        }
    }

    #[test]
    fn a_remote_with_a_password_refuses_to_send() {
        let tmp = tempfile::tempdir().unwrap();
        let k = tmp.path().join("k");
        std::fs::create_dir_all(&k).unwrap();
        let git = |args: &[&str]| {
            let out = std::process::Command::new("git")
                .args(args)
                .current_dir(&k)
                .output()
                .unwrap();
            assert!(out.status.success(), "git {args:?}");
        };
        git(&["init", "-q", "-b", "main"]);
        git(&["config", "user.name", "T"]);
        git(&["config", "user.email", "t@example.com"]);
        git(&["commit", "-q", "--allow-empty", "-m", "start"]);
        git(&[
            "remote",
            "add",
            "origin",
            "https://user:token@host/repo.git",
        ]);
        // A remote-tracking ref, as after a push, so the commit counts as pushed.
        git(&["update-ref", "refs/remotes/origin/main", "HEAD"]);
        git(&["branch", "-q", "--set-upstream-to=origin/main"]);
        let sources = Sources {
            home: tmp.path().into(),
            knowledge: k.clone(),
            public_skills: None,
            projects: Vec::new(),
        };
        let refused = build(&sources, 1, "https://hub", Vec::new(), 0).unwrap_err();
        assert_eq!(
            refused,
            "Your knowledge repo's address contains a password or token. Remove it from the remote URL, then send again."
        );
    }

    #[test]
    fn only_what_machines_use_is_pinned_at_its_upstream() {
        let tmp = tempfile::tempdir().unwrap();
        let git = |dir: &Path, args: &[&str]| -> String {
            let out = std::process::Command::new("git")
                .args(args)
                .current_dir(dir)
                .output()
                .unwrap();
            assert!(out.status.success(), "git {args:?}");
            String::from_utf8_lossy(&out.stdout).trim().to_owned()
        };
        let init = |name: &str| {
            let dir = tmp.path().join(name);
            std::fs::create_dir_all(&dir).unwrap();
            git(&dir, &["init", "-q", "-b", "main"]);
            git(&dir, &["config", "user.name", "T"]);
            git(&dir, &["config", "user.email", "t@example.com"]);
            git(&dir, &["commit", "-q", "--allow-empty", "-m", "start"]);
            dir
        };
        let k = init("k");
        let shop = init("shop");
        let sources = Sources {
            home: tmp.path().into(),
            knowledge: k.clone(),
            public_skills: None,
            projects: vec![mixtape_fs::Project {
                name: mixtape_core::kernel::Slug::new("shop").unwrap(),
                root: shop.clone(),
            }],
        };
        let (m, skipped) = build(&sources, 1, "https://hub", Vec::new(), 0).unwrap();
        assert_eq!(m.sources.len(), 1, "projects are never pinned");
        assert_eq!(m.sources[0].remote, None, "no remote: hub fetch");
        assert_eq!(
            m.sources[0].commit.as_str(),
            git(&k, &["rev-parse", "HEAD"])
        );
        assert_eq!(m.projects, Vec::new());
        assert_eq!(skipped.len(), 1);
        assert_eq!(skipped[0].source, "shop");
        assert!(
            skipped[0].reason.contains("can't find their checkouts"),
            "{skipped:?}"
        );

        let push_to_bare = |dir: &Path, bare_name: &str| -> PathBuf {
            let bare = tmp.path().join(bare_name);
            git(tmp.path(), &["init", "-q", "--bare", bare_name]);
            git(dir, &["remote", "add", "origin", bare.to_str().unwrap()]);
            git(dir, &["push", "-q", "-u", "origin", "main"]);
            bare
        };

        let bare = tmp.path().join("k.git");
        git(tmp.path(), &["init", "-q", "--bare", "k.git"]);
        git(&k, &["remote", "add", "origin", bare.to_str().unwrap()]);
        // A token alone in an https address is taken out; a user:password pair would
        // leave the project out instead (see project_remote).
        git(
            &shop,
            &[
                "remote",
                "add",
                "origin",
                "https://tok@git.example/o/shop.git",
            ],
        );
        let (_, skipped) = build(&sources, 1, "https://hub", Vec::new(), 0).unwrap();
        assert!(skipped[0].reason.contains("isn't pushed"), "{skipped:?}");

        git(&k, &["push", "-q", "-u", "origin", "main"]);
        std::fs::write(k.join("note.md"), "local\n").unwrap();
        git(&k, &["add", "note.md"]);
        git(&k, &["commit", "-q", "-m", "local only"]);
        let local_head = git(&k, &["rev-parse", "HEAD"]);
        let local_tree = git(&k, &["rev-parse", "HEAD^{tree}"]);

        let pub_dir = init("pub");
        let _ = push_to_bare(&pub_dir, "pub.git");
        let pub_pushed = git(&pub_dir, &["rev-parse", "HEAD"]);
        git(
            &pub_dir,
            &["commit", "-q", "--allow-empty", "-m", "unpushed"],
        );
        let sources = Sources {
            public_skills: Some(pub_dir),
            ..sources
        };

        let (m, skipped) = build(&sources, 1, "https://hub", Vec::new(), 0).unwrap();
        assert_eq!(skipped, Vec::new());
        assert_eq!(
            m.projects,
            [ProjectRef {
                name: mixtape_core::kernel::Slug::new("shop").unwrap(),
                remote: "https://git.example/o/shop.git".into(),
            }],
            "named with its remote, never its token, and not pinned"
        );
        assert_eq!(m.sources.len(), 2);
        assert_eq!(m.sources[0].id, SourceId::Knowledge);
        assert_eq!(m.sources[0].remote.as_deref(), bare.to_str());
        assert_eq!(m.sources[0].commit.as_str(), local_head);
        assert_eq!(m.sources[0].tree.as_str(), local_tree);
        assert_eq!(m.sources[1].id, SourceId::PublicSkills);
        assert_eq!(m.sources[1].commit.as_str(), pub_pushed);
    }
}
