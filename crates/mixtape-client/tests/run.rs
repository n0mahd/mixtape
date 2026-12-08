//! Whole passes against a temp home: local git repos stand in for the remotes, and
//! releases are signed with a P-256 key made here, exactly as a passkey would.

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;

use mixtape_client::config::{Config, Paths, State};
use mixtape_client::pass::{self, Fetched, Pass};
use mixtape_client::sources::{Hub, NoHub};
use mixtape_core::kernel::{HarnessKind, TreeHash};
use mixtape_core::release::{
    CommitId, FORMAT, Manifest, OwnerKey, Signature, SignedRelease, Source, SourceId,
};
use mixtape_verify::encode;
use p256::ecdsa::SigningKey;
use sha2::{Digest as _, Sha256};

const HUB: &str = "https://hub.example";
const RP: &str = "hub.example";

struct Key {
    id: Vec<u8>,
    signing: SigningKey,
    name: &'static str,
}

impl Key {
    fn new(seed: u8, name: &'static str) -> Self {
        Key {
            id: vec![seed; 16],
            signing: SigningKey::from_slice(&Sha256::digest([b'k', seed])).unwrap(),
            name,
        }
    }

    fn owner(&self) -> OwnerKey {
        OwnerKey {
            credential_id: encode(&self.id),
            alg: "es256".into(),
            public_key: encode(self.signing.verifying_key().to_sec1_point(false).as_bytes()),
            name: self.name.into(),
        }
    }

    /// A WebAuthn assertion over `challenge`, as a browser and authenticator make it.
    fn sign(&self, challenge: &[u8]) -> Signature {
        use p256::ecdsa::signature::Signer as _;
        let mut auth = Sha256::digest(RP.as_bytes()).to_vec();
        auth.push(0x05); // user present + verified
        auth.extend_from_slice(&1u32.to_be_bytes());
        let client = format!(
            r#"{{"type":"webauthn.get","challenge":"{}","origin":"{HUB}"}}"#,
            encode(challenge)
        );
        let mut message = auth.clone();
        message.extend_from_slice(&Sha256::digest(client.as_bytes()));
        let sig: p256::ecdsa::Signature = self.signing.sign(&message);
        Signature {
            credential_id: encode(&self.id),
            authenticator_data: encode(&auth),
            client_data_json: encode(client.as_bytes()),
            signature: encode(sig.to_der().as_bytes()),
        }
    }
}

fn git(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .current_dir(dir)
        .args(["-c", "user.name=t", "-c", "user.email=t@example.invalid"])
        .args([
            "-c",
            "init.defaultBranch=main",
            "-c",
            "commit.gpgsign=false",
        ])
        .args(args)
        .output()
        .unwrap();
    assert!(out.status.success(), "git {args:?}: {out:?}");
    String::from_utf8(out.stdout).unwrap().trim().to_owned()
}

/// Writes a file; `*.sh` files are made executable, as hook scripts are committed.
fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
    if path.extension().is_some_and(|e| e == "sh") {
        use std::os::unix::fs::PermissionsExt as _;
        fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
    }
}

/// A repo made of `files`, committed; returns it as a release source.
fn repo(dir: &Path, id: SourceId, files: &[(&str, &str)]) -> Source {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "--quiet"]);
    for (path, text) in files {
        write(&dir.join(path), text);
        // Hook scripts are committed executable, as they must be to run.
        if Path::new(path).extension().is_some_and(|e| e == "sh") {
            fs::set_permissions(dir.join(path), fs::Permissions::from_mode(0o755)).unwrap();
        }
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "--quiet", "-m", "store"]);
    source(dir, id)
}

/// `dir`'s HEAD as a release source.
fn source(dir: &Path, id: SourceId) -> Source {
    Source {
        id,
        remote: Some(dir.to_string_lossy().into_owned()),
        commit: CommitId::new(git(dir, &["rev-parse", "HEAD"])).unwrap(),
        tree: TreeHash::new(git(dir, &["rev-parse", "HEAD^{tree}"])).unwrap(),
    }
}

struct World {
    _tmp: tempfile::TempDir,
    /// Where pinned trees come from before the remotes; none unless a test sets one.
    hub: Box<dyn Hub>,
    paths: Paths,
    config: Config,
    state: State,
    sources: Vec<Source>,
    adopt: PathBuf,
}

const HOOK: &str =
    "description = \"Guard\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n";

impl Drop for World {
    /// Mixtape's copies are sealed read-only; give their folders the write bit back so the
    /// temp folder can be removed.
    fn drop(&mut self) {
        let mut dirs = vec![self.paths.home.clone()];
        while let Some(d) = dirs.pop() {
            let Ok(m) = fs::symlink_metadata(&d) else {
                continue;
            };
            if m.is_dir() {
                let mode = m.permissions().mode() | 0o700;
                let _ = fs::set_permissions(&d, fs::Permissions::from_mode(mode));
                dirs.extend(
                    fs::read_dir(&d)
                        .into_iter()
                        .flatten()
                        .flatten()
                        .map(|e| e.path()),
                );
            }
        }
    }
}

impl World {
    fn new(key: &Key) -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().canonicalize().unwrap();
        let home = root.join("home");
        for marker in [".claude", ".codex"] {
            fs::create_dir_all(home.join(marker)).unwrap();
        }
        let knowledge = repo(
            &root.join("remotes/knowledge"),
            SourceId::Knowledge,
            &[
                ("AGENTS.md", "# Global\n"),
                ("skills/alpha/SKILL.md", "---\nname: alpha\n---\n"),
                ("skills/gamma/SKILL.md", "---\nname: gamma\n---\n"),
                ("hooks/guard/hook.toml", HOOK),
                ("hooks/guard/run.sh", "#!/bin/sh\nexit 0\n"),
                (
                    "agents/reviewer.md",
                    "---\nname: reviewer\ndescription: Reviews code.\n---\nReview.\n",
                ),
                (
                    "agents/planner.md",
                    "---\nname: planner\ndescription: Plans work.\n---\nPlan.\n",
                ),
            ],
        );
        let public = repo(
            &root.join("remotes/public"),
            SourceId::PublicSkills,
            &[
                ("beta/SKILL.md", "---\nname: beta\n---\n"),
                ("alpha/SKILL.md", "---\nname: alpha\n---\n"),
            ],
        );
        let adopt = root.join("old-skills");
        fs::create_dir_all(adopt.join("alpha")).unwrap();
        World {
            _tmp: tmp,
            hub: Box::new(NoHub),
            paths: Paths::new(&home),
            config: Config {
                hub: HUB.into(),
                client_id: "c1".into(),
                token: "t".into(),
                machine: "box".into(),
                adopt: vec![adopt.to_string_lossy().into_owned()],
                project_roots: mixtape_client::config::default_project_roots(),
                memory_store: None,
                cookies: mixtape_client::config::CookiesConfig::default(),
                artifacts: mixtape_client::config::ArtifactsConfig::default(),
            },
            state: State {
                owner_keys: vec![key.owner()],
                ..State::default()
            },
            sources: vec![knowledge, public],
            adopt,
        }
    }

    fn home(&self) -> &Path {
        &self.paths.home
    }

    fn copy(&self, rel: &str) -> PathBuf {
        self.paths.sources.join(rel)
    }

    fn manifest(&self, number: u64, keys: &[&Key]) -> Manifest {
        Manifest {
            format: FORMAT,
            number,
            created: 0,
            hub: HUB.into(),
            sources: self.sources.clone(),
            owner_keys: keys.iter().map(|k| k.owner()).collect(),
            projects: Vec::new(),
            delegations_not_before: None,
            client_builds: std::collections::BTreeMap::new(),
        }
    }

    /// Runs a pass and keeps the resulting state, as `mixtaped run` does.
    fn run(&mut self, release: &SignedRelease, dry_run: bool) -> Pass {
        let pass = pass::run(
            &self.paths,
            &self.config,
            &self.state,
            Fetched::Release(Box::new(release.clone())),
            &*self.hub,
            dry_run,
            1,
        );
        self.state = pass.state.clone();
        pass
    }
}

fn signed(manifest: &Manifest, by: &Key) -> SignedRelease {
    let bytes = serde_json::to_vec(manifest).unwrap();
    SignedRelease::owner(
        manifest.number,
        encode(&bytes),
        by.sign(&Sha256::digest(&bytes)),
    )
}

/// Every entry under `dir`, without following links: link targets, file bytes and modes.
fn snapshot(dir: &Path) -> BTreeMap<PathBuf, String> {
    fn walk(dir: &Path, out: &mut BTreeMap<PathBuf, String>) {
        for e in fs::read_dir(dir).into_iter().flatten().flatten() {
            let p = e.path();
            let m = fs::symlink_metadata(&p).unwrap();
            let v = if m.file_type().is_symlink() {
                format!("link {}", fs::read_link(&p).unwrap().display())
            } else if m.is_dir() {
                walk(&p, out);
                "dir".to_owned()
            } else {
                format!(
                    "file {:o} {}",
                    m.permissions().mode(),
                    String::from_utf8_lossy(&fs::read(&p).unwrap())
                )
            };
            out.insert(p, v);
        }
    }
    let mut out = BTreeMap::new();
    walk(dir, &mut out);
    out
}

/// The home, minus Mixtape's own cache of local copies (and the folders holding it).
fn harness_files(w: &World) -> BTreeMap<PathBuf, String> {
    let mut s = snapshot(w.home());
    s.retain(|p, _| !p.starts_with(&w.paths.sources) && !w.paths.sources.starts_with(p));
    s
}

fn link(path: &Path) -> PathBuf {
    fs::read_link(path).unwrap_or_else(|e| panic!("{}: {e}", path.display()))
}

#[test]
fn full_run_installs_everything_and_a_second_run_changes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    write(&w.home().join(".claude/CLAUDE.md"), "# Mine\n");
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    let h = w.home().to_path_buf();
    for dir in [".claude/skills", ".agents/skills"] {
        assert_eq!(
            link(&h.join(dir).join("alpha")),
            w.copy("knowledge/skills/alpha")
        );
        assert_eq!(
            link(&h.join(dir).join("gamma")),
            w.copy("knowledge/skills/gamma")
        );
        assert_eq!(
            link(&h.join(dir).join("beta")),
            w.copy("public-skills/beta")
        );
        assert!(h.join(dir).join("beta/SKILL.md").is_file());
    }
    assert!(
        !h.join(".config/opencode").exists() && !h.join(".pi").exists(),
        "absent harnesses get nothing"
    );
    assert_eq!(
        link(&h.join(".codex/AGENTS.md")),
        w.copy("knowledge/AGENTS.md")
    );
    let claude_md = fs::read_to_string(h.join(".claude/CLAUDE.md")).unwrap();
    let import = format!("@{}", w.copy("knowledge/AGENTS.md").display());
    assert_eq!(claude_md, format!("# Mine\n{import}\n"));

    let script = w.copy("knowledge/hooks/guard/run.sh");
    let marker = format!("{} # mixtape:guard", script.display());
    for config in [".claude/settings.json", ".codex/hooks.json"] {
        let text = fs::read_to_string(h.join(config)).unwrap();
        assert!(text.contains(&marker), "{config}: {text}");
    }
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("skill alpha is in both")),
        "{:?}",
        pass.problems
    );
    assert_eq!(w.state.last_applied, Some(1));

    let claude = &pass.report.harnesses[0];
    assert_eq!(claude.skills_from_mixtape, 3);
    assert_eq!(claude.instructions, "imports");
    assert_eq!(claude.hooks_managed, 1);
    let codex = &pass.report.harnesses[1];
    assert_eq!(
        (codex.skills_from_mixtape, codex.instructions.as_str()),
        (3, "linked"),
        "each skill once: Codex no longer gets a second copy in ~/.codex/skills"
    );
    assert_eq!(pass.report.release, Some(1));

    let before = snapshot(w.home());
    let again = w.run(&release, false);
    assert!(!again.failed, "{:?}", again.problems);
    assert!(
        again.lines.is_empty(),
        "an idle run prints nothing: {:?}",
        again.lines
    );
    assert_eq!(snapshot(w.home()), before, "the second run is idempotent");
}

#[test]
fn own_folders_and_foreign_links_stay_and_adopted_links_move() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    write(&h.join(".claude/skills/alpha/SKILL.md"), "mine\n");
    fs::create_dir_all(h.join(".agents/skills")).unwrap();
    symlink(w.adopt.join("alpha"), h.join(".agents/skills/alpha")).unwrap();
    fs::create_dir_all(h.join(".agents/skills")).unwrap();
    symlink("/elsewhere/beta", h.join(".agents/skills/beta")).unwrap();

    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        fs::read_to_string(h.join(".claude/skills/alpha/SKILL.md")).unwrap(),
        "mine\n"
    );
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("~/.claude/skills/alpha is your own folder"))
    );
    assert_eq!(
        link(&h.join(".agents/skills/alpha")),
        w.copy("knowledge/skills/alpha")
    );
    assert_eq!(
        link(&h.join(".agents/skills/beta")),
        PathBuf::from("/elsewhere/beta")
    );
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("~/.agents/skills/beta links to /elsewhere/beta")),
        "{:?}",
        pass.problems
    );

    assert_eq!(pass.left_alone.len(), 2, "{:?}", pass.left_alone);
    assert_eq!(
        pass.summary,
        vec![
            "Applied update 1 for Claude Code and Codex: linked 4 skills, 2 subagents and the global instructions, and updated Mixtape's hooks.".to_owned(),
            format!(
                "Replaced by links to Mixtape's copies: ~/.agents/skills/alpha (was a link to {}). Nothing else of yours was deleted; ~/.claude/CLAUDE.md gained one import line.",
                w.adopt.join("alpha").display()
            ),
            "Left 2 things alone because Mixtape doesn't manage them; `mixtaped status` lists them."
                .to_owned(),
        ]
    );
}

#[test]
fn the_summary_says_what_was_linked_for_which_agents() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    write(&w.home().join(".claude/CLAUDE.md"), "# Mine\n");
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        pass.summary,
        vec![
            "Applied update 1 for Claude Code and Codex: linked 4 skills, 2 subagents and the global instructions, and updated Mixtape's hooks.",
            "Nothing of yours was deleted or replaced; ~/.claude/CLAUDE.md gained one import line.",
        ]
    );

    let again = w.run(&release, false);
    assert_eq!(
        again.summary,
        vec![
            "Applied update 1 for Claude Code and Codex: everything was already in place.",
            "Nothing of yours was deleted or replaced.",
        ]
    );

    let nothing = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Nothing,
        &NoHub,
        false,
        2,
    );
    assert_eq!(
        nothing.summary,
        vec!["The hub has no signed update yet, so there is nothing to link."]
    );
}

#[test]
fn the_summary_says_when_no_agent_is_set_up() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    for marker in [".claude", ".codex"] {
        fs::remove_dir_all(w.home().join(marker)).unwrap();
    }
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        pass.summary,
        vec![
            "Update 1 has nothing to link here: no agents are set up for this login yet. mixtaped links them on its next run after you install one."
        ]
    );
}

/// Applies release 2 cleanly, then checks that `bad` is refused and changes nothing.
fn assert_refused(make_bad: impl FnOnce(&World, &Key) -> SignedRelease, why: &str) {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    // A change the bad release would undo, were it applied.
    fs::remove_file(w.home().join(".claude/skills/gamma")).unwrap();

    let bad = make_bad(&w, &key);
    let files = harness_files(&w);
    let state = w.state.clone();
    let pass = w.run(&bad, false);
    assert!(pass.failed, "{why}: not refused");
    assert!(
        pass.problems
            .iter()
            .any(|p| p.starts_with("refused update") && p.contains(why)),
        "{why}: {:?}",
        pass.problems
    );
    assert_eq!(w.state, state, "{why}: state changed");
    assert_eq!(harness_files(&w), files, "{why}: files changed");
    assert_eq!(pass.report.release, Some(2));
}

#[test]
fn a_bad_signature_is_refused() {
    assert_refused(
        |w, key| {
            let mut r = signed(&w.manifest(3, &[key]), key);
            let other = signed(&w.manifest(4, &[key]), key);
            r.signature.as_mut().unwrap().signature = other.signature.unwrap().signature;
            r
        },
        "signature doesn't verify",
    );
}

#[test]
fn an_untrusted_key_is_refused() {
    assert_refused(
        |w, _| {
            let stranger = Key::new(9, "Stranger");
            signed(&w.manifest(3, &[&stranger]), &stranger)
        },
        "isn't an owner key",
    );
}

#[test]
fn a_lower_number_is_refused() {
    assert_refused(|w, key| signed(&w.manifest(1, &[key]), key), "no rollbacks");
}

#[test]
fn a_reused_number_with_other_contents_is_refused() {
    assert_refused(
        |w, key| {
            let mut m = w.manifest(2, &[key]);
            m.created = 99;
            signed(&m, key)
        },
        "reuses the number 2",
    );
}

#[test]
fn a_tree_mismatch_is_refused() {
    assert_refused(
        |w, key| {
            let mut m = w.manifest(3, &[key]);
            m.sources[1].tree = TreeHash::new("0".repeat(40)).unwrap();
            signed(&m, key)
        },
        "but the update pins",
    );
}

#[test]
fn a_run_with_nothing_new_leaves_the_copies_alone_but_restores_a_drifted_one() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let release = signed(&w.manifest(1, &[&key]), &key);
    assert!(!w.run(&release, false).failed);

    let index = |w: &World| {
        fs::metadata(w.copy("knowledge/.git/index"))
            .unwrap()
            .modified()
            .unwrap()
    };
    let before = index(&w);
    std::thread::sleep(std::time::Duration::from_millis(20));
    assert!(!w.run(&release, false).failed);
    assert_eq!(index(&w), before, "no checkout when nothing changed");

    // The copy's files are read-only; one made writable and edited is kept, then put right.
    let skill = w.copy("knowledge/skills/alpha/SKILL.md");
    fs::set_permissions(&skill, fs::Permissions::from_mode(0o644)).unwrap();
    fs::set_permissions(skill.parent().unwrap(), fs::Permissions::from_mode(0o755)).unwrap();
    write(&skill, "edited by hand\n");
    write(&w.copy("knowledge/skills/alpha/stray.md"), "x\n");
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "---\nname: alpha\n---\n"
    );
    assert!(!w.copy("knowledge/skills/alpha/stray.md").exists());
    assert_eq!(pass.report.kept.len(), 2, "{:?}", pass.report.kept);
    assert_eq!(
        fs::metadata(&skill).unwrap().permissions().mode() & 0o222,
        0,
        "read-only again"
    );
}

#[test]
fn new_keys_are_trusted_only_once_their_release_applied() {
    let old = Key::new(1, "Old");
    let new = Key::new(2, "New");
    let mut w = World::new(&old);

    // Release 1 rotates to the new key but can't apply: its tree doesn't match.
    let mut m = w.manifest(1, &[&new]);
    m.sources[0].tree = TreeHash::new("0".repeat(40)).unwrap();
    assert!(w.run(&signed(&m, &old), false).failed);
    assert_eq!(w.state.owner_keys, vec![old.owner()]);

    let rotate = signed(&w.manifest(1, &[&new]), &old);
    let pass = w.run(&rotate, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(w.state.owner_keys, vec![new.owner()]);

    // The same release, fetched again, still applies though its signer is now dropped.
    assert!(!w.run(&rotate, false).failed);

    let pass = w.run(&signed(&w.manifest(2, &[&old]), &old), false);
    assert!(pass.failed);
    assert!(
        pass.problems[0].contains("isn't an owner key"),
        "{:?}",
        pass.problems
    );
    assert_eq!(w.state.last_applied, Some(1));

    assert!(!w.run(&signed(&w.manifest(2, &[&new]), &new), false).failed);
    assert_eq!(w.state.last_applied, Some(2));
}

#[test]
fn a_dry_run_changes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let first = signed(&w.manifest(1, &[&key]), &key);

    let before = harness_files(&w);
    let pass = w.run(&first, true);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        harness_files(&w),
        before,
        "only Mixtape's own copies are fetched"
    );
    assert!(w.copy("knowledge/AGENTS.md").is_file());
    assert_eq!(w.state.last_applied, None);

    assert!(!w.run(&first, false).failed);
    fs::remove_file(w.home().join(".codex/AGENTS.md")).unwrap();
    let before = snapshot(w.home());
    let state = w.state.clone();
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), true);
    assert_eq!(snapshot(w.home()), before);
    assert_eq!(w.state, state);
    assert!(
        pass.lines
            .iter()
            .any(|l| l.starts_with("would link ~/.codex/AGENTS.md")),
        "{:?}",
        pass.lines
    );
}

#[test]
fn an_unreachable_hub_changes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    assert!(!w.run(&signed(&w.manifest(1, &[&key]), &key), false).failed);
    let before = snapshot(w.home());
    let pass = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Unreachable("connection refused".into()),
        &NoHub,
        false,
        2,
    );
    assert_eq!(snapshot(w.home()), before);
    // Only when the run of failed contacts began is kept, for the next report to say.
    assert_eq!(
        pass.state.last_contact_error,
        Some(mixtape_core::distribution::ContactError {
            at: 2,
            kind: mixtape_core::distribution::NetErrorKind::Other
        })
    );
    assert_eq!(
        mixtape_client::config::State {
            last_contact_error: None,
            ..pass.state.clone()
        },
        w.state
    );
    assert!(
        pass.problems[0].contains("agents keep using the local copies (update 1)"),
        "{:?}",
        pass.problems
    );
}

#[test]
fn config_and_state_are_private() {
    let key = Key::new(1, "Laptop");
    let w = World::new(&key);
    w.config.save(&w.paths.config).unwrap();
    w.state.save(&w.paths.state).unwrap();
    for f in [&w.paths.config, &w.paths.state] {
        assert_eq!(fs::metadata(f).unwrap().permissions().mode() & 0o777, 0o600);
        let dir = f.parent().unwrap();
        assert_eq!(
            fs::metadata(dir).unwrap().permissions().mode() & 0o777,
            0o700
        );
    }
    let back = Config::load(&w.paths.config).unwrap();
    assert_eq!(back.adopt, w.config.adopt);
    assert!(!format!("{back:?}").contains("token: \"t\""));
    assert_eq!(State::load(&w.paths.state).unwrap(), w.state);
}

#[test]
fn each_harness_gets_its_skills_in_one_folder() {
    // Codex reads ~/.agents/skills and ~/.codex/skills; links go only in the first.
    let home = tempfile::tempdir().unwrap();
    std::fs::create_dir_all(home.path().join(".codex")).unwrap();
    std::fs::create_dir_all(home.path().join(".claude")).unwrap();
    std::fs::create_dir_all(home.path().join(".config/opencode")).unwrap();
    let src = home.path().join("src/skills/demo");
    std::fs::create_dir_all(&src).unwrap();
    std::fs::write(src.join("SKILL.md"), "---\ndescription: d\n---\n").unwrap();
    let desired = mixtape_client::desired::Desired {
        skills: [("demo".to_owned(), src.clone())].into_iter().collect(),
        ..Default::default()
    };
    let plan = mixtape_client::plan::plan(home.path(), &desired, &[home.path().join("src")]);
    let text = format!("{:?}", plan.actions);
    assert!(text.contains(".agents/skills"), "{text}");
    assert!(text.contains(".claude/skills"), "{text}");
    assert!(
        !text.contains(".codex/skills"),
        "Codex would see the skill twice: {text}"
    );
    assert!(
        !text.contains("opencode/skills"),
        "OpenCode already reads Claude's and Codex's: {text}"
    );
}

#[test]
fn grok_build_gets_the_global_instructions_and_nothing_twice() {
    // Grok Build reads ~/.agents/skills, ~/.claude/skills and Claude's hooks itself, so with
    // Claude Code set up it only needs its own AGENTS.md link (decisions 0022, 0026).
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let mine = r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"mine.sh"}]}]}}"#;
    write(&h.join(".grok/hooks/mine.json"), mine);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        pass.problems.iter().all(|p| !p.contains(".grok")),
        "{:?}",
        pass.problems
    );
    assert_eq!(
        link(&h.join(".grok/AGENTS.md")),
        w.copy("knowledge/AGENTS.md")
    );
    assert!(!h.join(".grok/skills").exists(), "Grok already reads them");
    assert_eq!(
        fs::read_dir(h.join(".grok/hooks")).unwrap().count(),
        1,
        "Claude's copy of the hook reaches Grok, so no mixtape.json"
    );
    assert_eq!(
        fs::read_to_string(h.join(".grok/hooks/mine.json")).unwrap(),
        mine
    );
    let grok = pass
        .report
        .harnesses
        .iter()
        .find(|r| r.kind == HarnessKind::Grok)
        .unwrap();
    assert_eq!(
        (grok.instructions.as_str(), grok.hooks_managed),
        ("linked", 0)
    );
}

#[test]
fn grok_build_without_claude_gets_mixtape_hooks_in_its_own_file() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    fs::remove_dir_all(h.join(".claude")).unwrap();
    let mine = r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"mine.sh"}]}]}}"#;
    write(&h.join(".grok/hooks/mine.json"), mine);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    let mixtape = fs::read_to_string(h.join(".grok/hooks/mixtape.json")).unwrap();
    let json: serde_json::Value = serde_json::from_str(&mixtape).unwrap();
    let command = json["hooks"]["PreToolUse"][0]["hooks"][0]["command"]
        .as_str()
        .unwrap();
    assert!(command.ends_with("# mixtape:guard"), "{mixtape}");
    assert_eq!(
        json["hooks"]["PreToolUse"][0]["matcher"], "Bash",
        "{mixtape}"
    );
    assert_eq!(
        fs::read_to_string(h.join(".grok/hooks/mine.json")).unwrap(),
        mine,
        "the owner's hook file is untouched"
    );
    let grok = pass
        .report
        .harnesses
        .iter()
        .find(|r| r.kind == HarnessKind::Grok)
        .unwrap();
    assert_eq!(grok.hooks_managed, 1);

    // Claude Code arrives: its copy now reaches Grok, so Mixtape's Grok file goes.
    fs::create_dir_all(h.join(".claude")).unwrap();
    let again = w.run(&release, false);
    assert!(!again.failed, "{:?}", again.problems);
    assert!(!h.join(".grok/hooks/mixtape.json").exists());
    assert!(h.join(".grok/hooks/mine.json").exists());
}

/// Commits the knowledge remote as it now stands and pins that in the world's release.
fn recommit_knowledge(w: &mut World) {
    let dir = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    w.sources[0] = repo(&dir, SourceId::Knowledge, &[]);
}

#[test]
fn subagents_are_linked_for_claude_and_pruned_when_removed() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let first = signed(&w.manifest(1, &[&key]), &key);
    let pass = w.run(&first, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    for name in ["reviewer", "planner"] {
        let md = format!("{name}.md");
        assert_eq!(
            link(&h.join(".claude/agents").join(&md)),
            w.copy("knowledge/agents").join(&md)
        );
        // Codex gets its own file, rendered into Mixtape's copies and linked.
        let toml = format!("{name}.toml");
        let rendered = w.copy("rendered/codex/agents").join(&toml);
        assert_eq!(link(&h.join(".codex/agents").join(&toml)), rendered);
        let text = fs::read_to_string(&rendered).unwrap();
        assert!(
            text.contains(&format!("name = \"{name}\"")) && text.contains("developer_instructions"),
            "{text}"
        );
        let mode = fs::metadata(&rendered).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o444, "Mixtape's rendered copies are read-only");
    }
    let claude = &pass.report.harnesses[0];
    assert_eq!(claude.kind, HarnessKind::ClaudeCode);
    assert_eq!(claude.agents_from_mixtape, 2);
    assert_eq!(pass.report.harnesses[1].agents_from_mixtape, 2);

    let before = snapshot(w.home());
    let again = w.run(&first, false);
    assert!(!again.failed, "{:?}", again.problems);
    assert_eq!(snapshot(w.home()), before, "the second run is idempotent");

    fs::remove_file(PathBuf::from(w.sources[0].remote.as_ref().unwrap()).join("agents/planner.md"))
        .unwrap();
    recommit_knowledge(&mut w);
    let next = signed(&w.manifest(2, &[&key]), &key);
    let pass = w.run(&next, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        pass.lines
            .iter()
            .any(|l| l.starts_with("remove link ~/.claude/agents/planner.md")),
        "{:?}",
        pass.lines
    );
    assert!(fs::symlink_metadata(h.join(".claude/agents/planner.md")).is_err());
    assert!(h.join(".claude/agents/reviewer.md").is_file());
    assert!(fs::symlink_metadata(h.join(".codex/agents/planner.toml")).is_err());
    assert!(
        !w.copy("rendered/codex/agents/planner.toml").exists(),
        "the rendered copy goes with it"
    );
    assert_eq!(pass.report.harnesses[0].agents_from_mixtape, 1);
    assert_eq!(pass.report.harnesses[1].agents_from_mixtape, 1);
    let dry = w.run(&next, true);
    assert_eq!(dry.lines, vec!["Nothing to change.".to_owned()]);
}

#[test]
fn a_dry_run_shows_subagent_links() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    assert!(!w.run(&signed(&w.manifest(1, &[&key]), &key), false).failed);
    fs::remove_file(w.home().join(".claude/agents/reviewer.md")).unwrap();
    let before = snapshot(w.home());
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), true);
    assert_eq!(snapshot(w.home()), before);
    assert!(
        pass.lines
            .iter()
            .any(|l| l.starts_with("would link ~/.claude/agents/reviewer.md")),
        "{:?}",
        pass.lines
    );
}

#[test]
fn an_own_subagent_file_identical_to_mixtapes_becomes_its_link() {
    // Brought into Mixtape from this machine: the file now holds exactly what Mixtape holds,
    // so the link takes its place, with nothing to keep. One that differs stays.
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    write(
        &h.join(".claude/agents/reviewer.md"),
        "---\nname: reviewer\ndescription: Reviews code.\n---\nReview.\n",
    );
    write(
        &h.join(".claude/agents/planner.md"),
        "---\nname: planner\n---\nMine.\n",
    );

    let dry = w.run(&signed(&w.manifest(1, &[&key]), &key), true);
    assert!(
        dry.lines
            .iter()
            .any(|l| l.starts_with("would replace ~/.claude/agents/reviewer.md with a link")),
        "{:?}",
        dry.lines
    );
    assert!(
        fs::symlink_metadata(h.join(".claude/agents/reviewer.md"))
            .unwrap()
            .is_file()
    );

    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert_eq!(
        link(&h.join(".claude/agents/reviewer.md")),
        w.copy("knowledge/agents/reviewer.md")
    );
    assert_eq!(
        fs::read_to_string(h.join(".claude/agents/planner.md")).unwrap(),
        "---\nname: planner\n---\nMine.\n",
        "a file that differs is never replaced"
    );
    assert!(
        pass.problems.iter().any(|p| p.contains(
            "~/.claude/agents/planner.md is your own folder or file, so Mixtape didn't link its subagent planner.md"
        )),
        "{:?}",
        pass.problems
    );
    assert!(pass.report.kept.is_empty(), "{:?}", pass.report.kept);
    assert!(
        pass.summary
            .iter()
            .any(|l| l.contains("~/.claude/agents/reviewer.md (a copy of Mixtape's)")),
        "{:?}",
        pass.summary
    );
}

#[test]
fn own_subagent_files_stay_and_adopted_links_move() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    write(&h.join(".claude/agents/reviewer.md"), "mine\n");
    write(&w.adopt.join("agents/planner.md"), "old\n");
    symlink(
        w.adopt.join("agents/planner.md"),
        h.join(".claude/agents/planner.md"),
    )
    .unwrap();
    symlink("/elsewhere/helper.md", h.join(".claude/agents/helper.md")).unwrap();

    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        fs::read_to_string(h.join(".claude/agents/reviewer.md")).unwrap(),
        "mine\n"
    );
    assert!(
        pass.problems.iter().any(|p| p.contains(
            "~/.claude/agents/reviewer.md is your own folder or file, so Mixtape didn't link its subagent reviewer.md"
        )),
        "{:?}",
        pass.problems
    );
    assert_eq!(
        link(&h.join(".claude/agents/planner.md")),
        w.copy("knowledge/agents/planner.md")
    );
    assert_eq!(
        link(&h.join(".claude/agents/helper.md")),
        PathBuf::from("/elsewhere/helper.md"),
        "a link Mixtape doesn't manage stays"
    );
}

#[test]
fn without_claude_code_only_codex_gets_subagents() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    fs::remove_dir_all(h.join(".claude")).unwrap();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        !h.join(".claude").exists(),
        "nothing is made for Claude Code"
    );
    let counts: Vec<(HarnessKind, u32)> = pass
        .report
        .harnesses
        .iter()
        .filter(|r| r.agents_from_mixtape > 0)
        .map(|r| (r.kind, r.agents_from_mixtape))
        .collect();
    assert_eq!(counts, [(HarnessKind::Codex, 2)], "Codex still gets them");
}

#[test]
fn only_plain_top_level_markdown_files_are_subagents() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path();
    for f in [
        "good.md",
        "Bad_Name.md",
        ".hidden.md",
        "notes.txt",
        "sub/deep.md",
    ] {
        write(&k.join("agents").join(f), "x\n");
    }
    fs::create_dir_all(k.join("agents/folder.md")).unwrap();
    symlink("/etc/passwd", k.join("agents/link.md")).unwrap();
    check_in(k);
    let d = mixtape_client::desired::read(Some(k), None);
    assert_eq!(d.agents.keys().collect::<Vec<_>>(), ["good"]);
    for name in ["Bad_Name.md", "folder.md", "link.md"] {
        assert!(
            d.problems
                .iter()
                .any(|p| p.contains(&format!("subagent {name} skipped"))),
            "{name}: {:?}",
            d.problems
        );
    }
    assert_eq!(d.problems.len(), 3, "{:?}", d.problems);
}

/// `OpenCode` reads both `~/.claude/skills` and `~/.agents/skills`, where the same three skills
/// are linked; the hub's Machines page showed it with six.
#[test]
fn an_agent_reading_two_folders_counts_each_skill_once() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    fs::create_dir_all(w.home().join(".config/opencode")).unwrap();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    let opencode = pass
        .report
        .harnesses
        .iter()
        .find(|h| h.kind == HarnessKind::OpenCode)
        .unwrap();
    assert!(opencode.present);
    assert_eq!(opencode.skills_from_mixtape, 3);
}

/// A login the hub unpaired, or one never paired, is told so and how to pair, not that
/// the hub couldn't be reached.
#[test]
fn an_unpaired_login_is_told_how_to_pair() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    assert!(!w.run(&signed(&w.manifest(1, &[&key]), &key), false).failed);
    let before = snapshot(w.home());
    let pass = pass::run(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Unpaired,
        &NoHub,
        false,
        2,
    );
    assert!(pass.failed);
    assert_eq!(snapshot(w.home()), before);
    assert_eq!(pass.state, w.state);
    let p = &pass.problems[0];
    assert!(
        p.starts_with("this login isn't paired with https://hub.example any more"),
        "{p}"
    );
    assert!(p.contains("choose Pair on the hub's Machines page"), "{p}");
    assert!(!p.contains("couldn't reach"), "{p}");

    let tmp = tempfile::tempdir().unwrap();
    let fresh = Paths::new(tmp.path());
    for (e, file) in [
        (Config::load(&fresh.config).unwrap_err(), "client.toml"),
        (State::load(&fresh.state).unwrap_err(), "state.json"),
    ] {
        assert!(
            e.starts_with("this login isn't paired with a hub yet."),
            "{e}"
        );
        assert!(
            e.contains(file),
            "error should name the missing file {file}: {e}"
        );
        assert!(e.contains("mixtaped pair <hub-url> <code>"), "{e}");
    }
}

#[test]
fn a_hook_whose_script_isnt_executable_is_reported_not_installed() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let store = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    let script = store.join("hooks/guard/run.sh");
    fs::set_permissions(&script, fs::Permissions::from_mode(0o644)).unwrap();
    git(&store, &["commit", "--quiet", "-am", "plain script"]);
    w.sources[0] = source(&store, SourceId::Knowledge);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("hook guard skipped") && p.contains("isn't executable")),
        "{:?}",
        pass.problems
    );
    let claude = pass
        .report
        .harnesses
        .iter()
        .find(|r| r.kind == HarnessKind::ClaudeCode)
        .unwrap();
    assert_eq!(claude.hooks_managed, 0);
    let settings = fs::read_to_string(w.home().join(".claude/settings.json")).unwrap_or_default();
    assert!(!settings.contains("mixtape:guard"), "{settings}");
}

#[test]
fn a_hook_with_a_linked_script_is_reported_not_installed() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let store = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    // The script points at a file elsewhere in the repo, whose changes wouldn't show as
    // changes to this hook.
    write(&store.join("lib/real.sh"), "#!/bin/sh\nexit 0\n");
    fs::set_permissions(store.join("lib/real.sh"), fs::Permissions::from_mode(0o755)).unwrap();
    fs::remove_file(store.join("hooks/guard/run.sh")).unwrap();
    symlink("../../lib/real.sh", store.join("hooks/guard/run.sh")).unwrap();
    // A second hook whose script is real but sources a linked helper.
    write(
        &store.join("hooks/helped/hook.toml"),
        &HOOK.replace("Guard", "Helped"),
    );
    write(
        &store.join("hooks/helped/run.sh"),
        "#!/bin/sh\n. ./helper.sh\n",
    );
    fs::set_permissions(
        store.join("hooks/helped/run.sh"),
        fs::Permissions::from_mode(0o755),
    )
    .unwrap();
    symlink("../../lib/real.sh", store.join("hooks/helped/helper.sh")).unwrap();
    git(&store, &["add", "-A"]);
    git(&store, &["commit", "--quiet", "-m", "linked scripts"]);
    w.sources[0] = source(&store, SourceId::Knowledge);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    let has = |text: &str| pass.problems.iter().any(|p| p.contains(text));
    assert!(
        has("hook guard skipped: its script is a link, so machines will skip this hook"),
        "{:?}",
        pass.problems
    );
    assert!(
        has("hook helped skipped: its folder holds a link (helper.sh)"),
        "{:?}",
        pass.problems
    );
    let settings = fs::read_to_string(w.home().join(".claude/settings.json")).unwrap_or_default();
    assert!(
        !settings.contains("mixtape:guard") && !settings.contains("mixtape:helped"),
        "{settings}"
    );
}

// ---------------------------------------------------------------- MCP servers

const MCP: &str = r#"version = 1

[servers.cua]
kind = "local"
command = "~/bin/cua"
args = ["mcp", "$HOME/data", "--literal=~/x"]
env = { CUA_HOME = "~/cua", PLAIN = "0" }
requires = ["~/bin/cua"]

[servers.codex-only]
kind = "local"
command = "codex-tool"
harnesses = { only = ["codex"] }

[servers.not-here]
kind = "local"
command = "x"
requires = ["$HOME/missing/tool"]

[servers.later]
kind = "hub"
url = "https://example.invalid/mcp"
"#;

const CLAUDE_JSON: &str =
    "{\n  \"numStartups\": 7,\n  \"mcpServers\": {\n    \"cua\": {\"command\": \"cua\"}\n  }\n}\n";

/// Every agent harness Mixtape writes MCP servers for is set up, and the knowledge repo
/// holds `mcp` as its `mcp.toml`.
fn mcp_world(key: &Key, mcp: &str) -> World {
    let mut w = World::new(key);
    let h = w.home().to_path_buf();
    for marker in [".config/opencode", ".pi/agent", ".gemini/config"] {
        fs::create_dir_all(h.join(marker)).unwrap();
    }
    // Antigravity may leave an empty file behind.
    write(&h.join(".gemini/config/mcp_config.json"), "");
    write(&h.join("bin/cua"), "#!/bin/sh\n");
    write(&h.join(".claude.json"), CLAUDE_JSON);
    set_mcp(&mut w, mcp);
    w
}

/// Commits `mcp` as the knowledge repo's `mcp.toml`.
fn set_mcp(w: &mut World, mcp: &str) {
    write(
        &PathBuf::from(w.sources[0].remote.as_ref().unwrap()).join("mcp.toml"),
        mcp,
    );
    recommit_knowledge(w);
}

fn read_json(path: &Path) -> serde_json::Value {
    serde_json::from_slice(&fs::read(path).unwrap_or_else(|e| panic!("{}: {e}", path.display())))
        .unwrap()
}

fn has(pass: &Pass, words: &str) -> bool {
    pass.problems.iter().any(|p| p.contains(words))
}

#[test]
fn mcp_servers_reach_every_present_harness_and_a_second_run_changes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    let home = h.display().to_string();
    let release = signed(&w.manifest(1, &[&key]), &key);
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);

    // Claude Code: Mixtape's plugin folder; ~/.claude.json is only read.
    let plugin = h.join(".claude/skills/mixtape-mcp");
    let manifest = read_json(&plugin.join(".claude-plugin/plugin.json"));
    assert_eq!(manifest["name"], "mixtape-mcp");
    let claude = read_json(&plugin.join(".mcp.json"));
    assert_eq!(
        claude["mcpServers"]["cua"],
        serde_json::json!({
            "type": "stdio",
            "command": format!("{home}/bin/cua"),
            "args": ["mcp", format!("{home}/data"), "--literal=~/x"],
            "env": {"CUA_HOME": format!("{home}/cua"), "PLAIN": "0"},
        })
    );
    assert_eq!(
        claude["mcpServers"].as_object().unwrap().len(),
        1,
        "only cua is for Claude Code"
    );
    assert_eq!(
        fs::read_to_string(h.join(".claude.json")).unwrap(),
        CLAUDE_JSON
    );
    assert!(
        has(
            &pass,
            "cua is also set up by hand in Claude Code; remove it there to avoid duplicates"
        ),
        "{:?}",
        pass.problems
    );
    assert_eq!(
        pass.report.harnesses[0].skills_outside, 0,
        "the plugin folder isn't counted as a skill"
    );

    // Codex: marked tables.
    let codex = fs::read_to_string(h.join(".codex/config.toml")).unwrap();
    assert!(
        codex.contains("[mcp_servers.cua] # mixtape:cua\n"),
        "{codex}"
    );
    assert!(
        codex.contains(&format!("command = \"{home}/bin/cua\"")),
        "{codex}"
    );
    assert!(
        codex.contains("[mcp_servers.cua.env] # mixtape:cua\n"),
        "{codex}"
    );
    assert!(
        codex.contains("[mcp_servers.codex-only] # mixtape:codex-only\n"),
        "{codex}"
    );

    // OpenCode, Pi and Antigravity.
    let opencode = fs::read_to_string(h.join(".config/opencode/opencode.jsonc")).unwrap();
    assert!(opencode.contains("// mixtape:cua"), "{opencode}");
    assert!(!opencode.contains("codex-only"), "{opencode}");
    assert!(!h.join(".config/opencode/opencode.json").exists());
    for file in [".pi/agent/mcp.json", ".gemini/config/mcp_config.json"] {
        let json = read_json(&h.join(file));
        assert_eq!(
            json["mcpServers"]["cua"]["command"],
            format!("{home}/bin/cua"),
            "{file}"
        );
        assert_eq!(
            json["mixtape:mcpServers"],
            serde_json::json!(["cua"]),
            "{file}"
        );
    }

    let counts: Vec<(HarnessKind, u32)> = pass
        .report
        .harnesses
        .iter()
        .filter(|r| r.mcp_from_mixtape > 0)
        .map(|r| (r.kind, r.mcp_from_mixtape))
        .collect();
    assert_eq!(
        counts,
        [
            (HarnessKind::ClaudeCode, 1),
            (HarnessKind::Codex, 2),
            (HarnessKind::OpenCode, 1),
            (HarnessKind::Pi, 1),
            (HarnessKind::Antigravity, 1),
        ]
    );

    let before = snapshot(w.home());
    let again = w.run(&release, false);
    assert!(!again.failed, "{:?}", again.problems);
    assert!(again.lines.is_empty(), "{:?}", again.lines);
    assert_eq!(snapshot(w.home()), before, "the second run is idempotent");
}

#[test]
fn servers_missing_here_or_invalid_are_skipped_and_reported() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    let codex = fs::read_to_string(h.join(".codex/config.toml")).unwrap();
    let opencode = fs::read_to_string(h.join(".config/opencode/opencode.jsonc")).unwrap();
    assert!(
        has(
            &pass,
            "MCP server not-here isn't set up on this machine: a path it requires is missing"
        ),
        "{:?}",
        pass.problems
    );
    assert!(
        has(
            &pass,
            "MCP server later skipped: `url` is only for servers reached by URL; this one names its keys in `env`"
        ),
        "{:?}",
        pass.problems
    );
    for text in [codex.as_str(), opencode.as_str()] {
        assert!(!text.contains("not-here") && !text.contains("later"));
    }
}

#[test]
fn a_dry_run_shows_mcp_changes() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let plugin = w.home().join(".claude/skills/mixtape-mcp");
    let release = signed(&w.manifest(1, &[&key]), &key);
    assert!(!w.run(&release, false).failed);
    // It shows what it would put back, and changes nothing.
    fs::remove_file(plugin.join(".mcp.json")).unwrap();
    let before = snapshot(w.home());
    let dry = w.run(&release, true);
    assert!(
        dry.lines.iter().any(|l| l
            == "would write ~/.claude/skills/mixtape-mcp/.mcp.json (Mixtape's MCP plugin for Claude Code: adds cua)"),
        "{:?}",
        dry.lines
    );
    assert_eq!(snapshot(w.home()), before);
}

#[test]
fn removed_servers_leave_and_the_claude_plugin_goes_with_the_last_one() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    write(&h.join(".codex/config.toml"), "# mine\nmodel = \"m\"\n");
    assert!(!w.run(&signed(&w.manifest(1, &[&key]), &key), false).failed);
    assert!(h.join(".claude/skills/mixtape-mcp/.mcp.json").is_file());

    set_mcp(
        &mut w,
        "version = 1\n[servers.codex-only]\nkind = \"local\"\ncommand = \"codex-tool\"\nharnesses = { only = [\"codex\"] }\n",
    );
    let next = signed(&w.manifest(2, &[&key]), &key);
    let pass = w.run(&next, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        pass.lines
            .iter()
            .any(|l| l.starts_with("remove folder ~/.claude/skills/mixtape-mcp ")),
        "{:?}",
        pass.lines
    );
    assert!(!h.join(".claude/skills/mixtape-mcp").exists());
    assert!(h.join(".claude/skills").is_dir());
    assert_eq!(
        fs::read_to_string(h.join(".claude.json")).unwrap(),
        CLAUDE_JSON
    );
    let codex = fs::read_to_string(h.join(".codex/config.toml")).unwrap();
    assert_eq!(
        codex,
        "# mine\nmodel = \"m\"\n\n[mcp_servers.codex-only] # mixtape:codex-only\ncommand = \"codex-tool\"\nargs = []\n"
    );
    // OpenCode's file was Mixtape's alone, so it goes; Pi's and Antigravity's stay as `{}`.
    assert!(!h.join(".config/opencode/opencode.jsonc").exists());
    assert_eq!(
        fs::read_to_string(h.join(".pi/agent/mcp.json")).unwrap(),
        "{}\n"
    );
    assert_eq!(
        fs::read_to_string(h.join(".gemini/config/mcp_config.json")).unwrap(),
        "{}\n"
    );

    set_mcp(&mut w, "version = 1\n");
    assert!(!w.run(&signed(&w.manifest(3, &[&key]), &key), false).failed);
    assert_eq!(
        fs::read_to_string(h.join(".codex/config.toml")).unwrap(),
        "# mine\nmodel = \"m\"\n",
        "the owner's file is back as it was"
    );
}

#[test]
fn a_broken_mcp_toml_changes_nothing_and_a_broken_server_keeps_its_entries() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    assert!(!w.run(&signed(&w.manifest(1, &[&key]), &key), false).failed);
    let files = harness_files(&w);

    // A typo in one server: it is reported and its entries stay; the rest still apply.
    set_mcp(
        &mut w,
        &MCP.replace("command = \"codex-tool\"", "comand = \"codex-tool\""),
    );
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        has(&pass, "MCP server codex-only skipped"),
        "{:?}",
        pass.problems
    );
    assert_eq!(harness_files(&w), files);

    // A file Mixtape can't read at all leaves every MCP entry as it is.
    set_mcp(&mut w, "version = 2\n");
    let pass = w.run(&signed(&w.manifest(3, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(has(&pass, "mcp.toml isn't valid"), "{:?}", pass.problems);
    assert_eq!(harness_files(&w), files);
    assert!(h.join(".claude/skills/mixtape-mcp/.mcp.json").is_file());
}

#[test]
fn absent_harnesses_get_no_mcp_files_and_hand_made_entries_stay() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let mine = "[mcp_servers.cua]\ncommand = \"my-cua\"\n";
    write(&h.join(".codex/config.toml"), mine);
    write(&h.join("bin/cua"), "#!/bin/sh\n");
    set_mcp(&mut w, MCP);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    for absent in [".config/opencode", ".pi", ".gemini"] {
        assert!(!h.join(absent).exists(), "{absent}");
    }
    assert!(
        !h.join(".claude.json").exists(),
        "Mixtape never makes ~/.claude.json"
    );
    let codex = fs::read_to_string(h.join(".codex/config.toml")).unwrap();
    assert!(codex.starts_with(mine), "{codex}");
    assert!(!codex.contains("mixtape:cua"), "{codex}");
    assert!(
        has(
            &pass,
            "MCP server cua is set up by hand in ~/.codex/config.toml, so Mixtape left it alone"
        ),
        "{:?}",
        pass.problems
    );
}

#[test]
fn a_plugin_folder_that_isnt_mixtape_is_left_alone() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    write(
        &h.join(".claude/skills/mixtape-mcp/.claude-plugin/plugin.json"),
        "{\"name\": \"mixtape-mcp\", \"description\": \"someone else's\"}\n",
    );
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(!h.join(".claude/skills/mixtape-mcp/.mcp.json").exists());
    assert!(
        has(&pass, "~/.claude/skills/mixtape-mcp isn't Mixtape's"),
        "{:?}",
        pass.problems
    );
}

#[test]
fn a_skill_cannot_take_the_plugin_folder_name() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path();
    write(&k.join("skills/mixtape-mcp/SKILL.md"), "x\n");
    write(&k.join("skills/fine/SKILL.md"), "x\n");
    let d = mixtape_client::desired::read(Some(k), None);
    assert_eq!(d.skills.keys().collect::<Vec<_>>(), ["fine"]);
    assert!(
        d.problems
            .iter()
            .any(|p| p.contains("skill mixtape-mcp skipped"))
    );
    assert!(
        d.mcp.is_some_and(|m| m.servers.is_empty()),
        "no mcp.toml is an empty list"
    );
}

/// A made-up value shaped like a GitHub token; not a real credential.
const FAKE_TOKEN: &str = "ghp_000000000000000000000000000000000000";

#[test]
fn a_server_holding_a_key_is_refused_and_the_key_is_never_repeated() {
    let key = Key::new(1, "Laptop");
    let toml = format!(
        "version = 1\n[servers.leaky]\nkind = \"local\"\ncommand = \"gh-mcp\"\nenv = {{ GITHUB_TOKEN = \"{FAKE_TOKEN}\" }}\n\n[servers.flagged]\nkind = \"local\"\ncommand = \"x\"\nargs = [\"--api-key\", \"{FAKE_TOKEN}\"]\n\n[servers.fine]\nkind = \"local\"\ncommand = \"fine-mcp\"\n"
    );
    let mut w = mcp_world(&key, &toml);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        has(
            &pass,
            "MCP server leaky skipped: env GITHUB_TOKEN: This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."
        ),
        "{:?}",
        pass.problems
    );
    assert!(
        has(
            &pass,
            "MCP server flagged skipped: an argument: This looks like a key"
        ),
        "{:?}",
        pass.problems
    );
    let report = serde_json::to_string(&pass.report).unwrap();
    for text in pass
        .problems
        .iter()
        .chain(&pass.lines)
        .chain(std::iter::once(&report))
    {
        assert!(!text.contains(FAKE_TOKEN), "{text}");
    }
    for (path, entry) in harness_files(&w) {
        assert!(!entry.contains(FAKE_TOKEN), "{}", path.display());
    }
    let codex = fs::read_to_string(w.home().join(".codex/config.toml")).unwrap();
    assert!(
        codex.contains("mixtape:fine") && !codex.contains("leaky"),
        "{codex}"
    );
}

#[test]
fn a_linked_mcp_toml_is_refused() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let remote = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    write(&remote.join("real-mcp.toml"), MCP);
    symlink("real-mcp.toml", remote.join("mcp.toml")).unwrap();
    recommit_knowledge(&mut w);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(
        has(&pass, "mcp.toml is a link, so this machine refuses it"),
        "{:?}",
        pass.problems
    );
    assert!(!w.home().join(".claude/skills/mixtape-mcp").exists());
    let codex = fs::read_to_string(w.home().join(".codex/config.toml")).unwrap_or_default();
    assert!(!codex.contains("mcp_servers"), "{codex}");
}

#[test]
fn a_server_running_files_from_a_repo_is_refused() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let remote = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    write(&remote.join("mcp/real/server.sh"), "#!/bin/sh\n");
    let copy = w.copy("knowledge");
    let adopted = w.adopt.join("server.sh");
    // A link elsewhere that leads into the copy counts as the copy.
    let linked = w.home().join("bin/linked");
    fs::create_dir_all(w.home().join("bin")).unwrap();
    symlink(&copy, &linked).unwrap();
    // The owner's own checkout of the knowledge repo, under another name.
    git(
        w.home(),
        &["clone", "-q", remote.to_str().unwrap(), "notes"],
    );
    let toml = format!(
        "version = 1\n[servers.in-copy]\nkind = \"local\"\ncommand = \"{0}/mcp/real/server.sh\"\n\n[servers.as-arg]\nkind = \"local\"\ncommand = \"node\"\nargs = [\"--root={0}/mcp\"]\n\n[servers.adopted]\nkind = \"local\"\ncommand = \"{1}\"\n\n[servers.in-env]\nkind = \"local\"\ncommand = \"node\"\nenv = {{ NODE_OPTIONS = \"--require {0}/mcp/real/x.js\" }}\n\n[servers.in-shell]\nkind = \"local\"\ncommand = \"sh\"\nargs = [\"-c\", \"exec ~/knowledge/bin/x\"]\n\n[servers.by-link]\nkind = \"local\"\ncommand = \"{2}/mcp/real/server.sh\"\n\n[servers.other-name]\nkind = \"local\"\ncommand = \"~/notes/mcp/real/server.sh\"\n\n[servers.relative]\nkind = \"local\"\ncommand = \"node\"\nargs = [\"notes/mcp/x.js\"]\n\n[servers.elsewhere]\nkind = \"local\"\ncommand = \"/usr/bin/true\"\n",
        copy.display(),
        adopted.display(),
        linked.display()
    );
    set_mcp(&mut w, &toml);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    let refused = [
        "adopted",
        "as-arg",
        "by-link",
        "in-copy",
        "in-env",
        "in-shell",
        "other-name",
        "relative",
    ];
    for name in refused {
        assert!(
            has(
                &pass,
                &format!(
                    "MCP server {name} refused: machines can't run MCP servers from a repo yet"
                )
            ),
            "{name}: {:?}",
            pass.problems
        );
    }
    assert_eq!(pass.report.mcp_skipped, refused);
    let codex = fs::read_to_string(w.home().join(".codex/config.toml")).unwrap();
    assert!(
        codex.contains("mixtape:elsewhere") && !codex.contains("in-copy"),
        "{codex}"
    );
}

#[test]
fn the_report_names_servers_per_agent_for_the_grid() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    let by_kind = |k: HarnessKind| pass.report.harnesses.iter().find(|r| r.kind == k).unwrap();
    assert_eq!(by_kind(HarnessKind::ClaudeCode).mcp_servers, ["cua"]);
    assert_eq!(by_kind(HarnessKind::ClaudeCode).mcp_by_hand, ["cua"]);
    assert_eq!(
        by_kind(HarnessKind::Codex).mcp_servers,
        ["codex-only", "cua"]
    );
    assert_eq!(pass.report.mcp_skipped, ["not-here"]);
    // An older hub reading this report still parses it.
    let json = serde_json::to_value(&pass.report).unwrap();
    assert!(json["harnesses"][0]["mcp_servers"].is_array());
}

#[test]
fn a_file_changed_after_planning_is_not_written() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path().join("knowledge");
    write(
        &k.join("mcp.toml"),
        "version = 1\n[servers.notes]\nkind = \"local\"\ncommand = \"notes-mcp\"\n",
    );
    let home = tmp.path().join("home");
    fs::create_dir_all(home.join(".codex")).unwrap();
    let config = home.join(".codex/config.toml");
    write(&config, "model = \"a\"\n");
    check_in(&k);
    let desired = mixtape_client::desired::read(Some(&k), None);
    let plan = mixtape_client::plan::plan(&home, &desired, &[]);
    assert!(
        plan.actions.iter().any(|a| a
            .describe(&home, &home)
            .contains("write ~/.codex/config.toml")),
        "{:?}",
        plan.actions
    );
    // The owner (or Codex) changes the file between planning and applying.
    write(&config, "model = \"b\"\n");
    let keeper = mixtape_client::keep::Keeper::new(&home.join("kept"), &home, 0);
    let failed = mixtape_client::apply::apply(&plan, &home, &keeper).failed;
    assert!(
        failed.iter().any(|f| f.contains(
            "it changed since the plan was made, so it was left as it is; the next run plans again"
        )),
        "{failed:?}"
    );
    assert_eq!(fs::read_to_string(&config).unwrap(), "model = \"b\"\n");
}

#[test]
fn the_first_edit_of_an_agents_file_keeps_a_copy_once() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    let mine = "# mine\nmodel = \"m\"\n";
    write(&h.join(".codex/config.toml"), mine);
    write(&h.join(".pi/agent/mcp.json"), "{\"settings\": {}}\n");
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    // mixtaped keeps its copies with the others it keeps (crate::keep), and reports them.
    let copy_of = |pass: &Pass, original: &str| {
        pass.report
            .kept
            .iter()
            .find(|k| k.original == original)
            .map(|k| h.join(k.copy.trim_start_matches("~/")))
    };
    let codex = copy_of(&pass, "~/.codex/config.toml").expect("a copy of Codex's config");
    assert_eq!(fs::read_to_string(&codex).unwrap(), mine);
    let pi = copy_of(&pass, "~/.pi/agent/mcp.json").expect("a copy of Pi's file");
    assert_eq!(fs::read_to_string(&pi).unwrap(), "{\"settings\": {}}\n");
    assert!(
        codex.starts_with(h.join(".local/state/mixtape-client/replaced")),
        "{}",
        codex.display()
    );
    assert!(
        pass.lines
            .iter()
            .any(|l| l.starts_with("keep a copy in ") && l.contains("write ~/.codex/config.toml")),
        "{:?}",
        pass.lines
    );
    // A later edit keeps its own copy (decision 0051); the first is never overwritten.
    set_mcp(&mut w, "version = 1\n");
    let pass = w.run(&signed(&w.manifest(2, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_ne!(copy_of(&pass, "~/.codex/config.toml"), Some(codex.clone()));
    assert_eq!(
        fs::read_to_string(&codex).unwrap(),
        mine,
        "never overwritten"
    );
}

#[test]
fn a_dry_run_names_every_destructive_step() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    write(&h.join(".codex/config.toml"), "# mine\n");
    assert!(!w.run(&signed(&w.manifest(1, &[&key]), &key), false).failed);
    // Drop cua, keep codex-only: entries go, a file goes, the plugin folder goes.
    set_mcp(
        &mut w,
        "version = 1\n[servers.codex-only]\nkind = \"local\"\ncommand = \"codex-tool\"\nharnesses = { only = [\"codex\"] }\n",
    );
    // A dry run plans from the local copy; bring it to the new commit first.
    let next = signed(&w.manifest(2, &[&key]), &key);
    let copies = w.paths.sources.join("knowledge");
    git(&copies, &["fetch", "-q", "origin"]);
    // Copies are read-only; this stands in for mixtaped's own checkout.
    let ok = Command::new("chmod")
        .args(["-R", "u+w"])
        .arg(&copies)
        .status()
        .unwrap()
        .success();
    assert!(ok);
    git(
        &copies,
        &["checkout", "-q", "--detach", w.sources[0].commit.as_str()],
    );
    // As mixtaped's own checkout would record it, so the copy holds no edits of its own.
    git(
        &copies,
        &[
            "update-ref",
            "refs/mixtape/applied",
            w.sources[0].commit.as_str(),
        ],
    );
    let dry = w.run(&next, true);
    for line in [
        "would keep a copy in ~/.local/state/mixtape-client/replaced and write ~/.codex/config.toml (update Mixtape's MCP servers: edits the file in place; removes cua)",
        "would keep a copy in ~/.local/state/mixtape-client/replaced and remove ~/.config/opencode/opencode.jsonc (Mixtape's entries were all it held)",
        "would write ~/.pi/agent/mcp.json (update Mixtape's MCP servers: edits the file in place; removes cua)",
        "would remove ~/.claude/skills/mixtape-mcp/.mcp.json (Mixtape's entries were all it held)",
        "would remove folder ~/.claude/skills/mixtape-mcp (no MCP server is meant for Claude Code)",
    ] {
        assert!(
            dry.lines.iter().any(|l| l == line),
            "{line}: {:?} {:?}",
            dry.lines,
            dry.problems
        );
    }
    assert!(
        h.join(".claude/skills/mixtape-mcp/.mcp.json").is_file(),
        "a dry run changes nothing"
    );
}

#[test]
fn codex_rewriting_its_config_doesnt_cost_mixtape_its_servers() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(&key, MCP);
    let h = w.home().to_path_buf();
    let release = signed(&w.manifest(1, &[&key]), &key);
    assert!(!w.run(&release, false).failed);
    let config = h.join(".codex/config.toml");
    assert!(
        h.join(".local/state/mixtape-client/codex-mcp.json")
            .is_file()
    );
    // What `codex mcp add other` does to the file (checked on Codex 0.172.0): every
    // comment on an [mcp_servers.*] header goes.
    let text = fs::read_to_string(&config).unwrap();
    let rewritten = text
        .replace(" # mixtape:cua", "")
        .replace(" # mixtape:codex-only", "")
        + "\n[mcp_servers.other]\ncommand = \"/bin/true\"\n";
    write(&config, &rewritten);
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        !pass
            .problems
            .iter()
            .any(|p| p.contains("set up by hand in ~/.codex/config.toml")),
        "{:?}",
        pass.problems
    );
    let now = fs::read_to_string(&config).unwrap();
    assert!(now.contains("[mcp_servers.cua] # mixtape:cua\n"), "{now}");
    assert!(now.contains("[mcp_servers.other]"), "{now}");
    let codex = pass
        .report
        .harnesses
        .iter()
        .find(|r| r.kind == HarnessKind::Codex)
        .unwrap();
    assert_eq!(codex.mcp_servers, ["codex-only", "cua"]);
}

#[test]
fn an_mcp_toml_over_the_shared_limit_is_refused() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path();
    let padding = format!("# {}\n", "x".repeat(300 * 1024));
    write(
        &k.join("mcp.toml"),
        &format!(
            "version = 1\n{padding}[servers.late]\nkind = \"local\"\ncommand = \"late-mcp\"\n"
        ),
    );
    let d = mixtape_client::desired::read(Some(k), None);
    assert!(d.mcp.is_none(), "left as they are");
    assert!(
        d.problems
            .iter()
            .any(|p| p.contains("at most 256 KiB, so this machine refuses it")),
        "{:?}",
        d.problems
    );
}

#[test]
fn a_skill_holding_files_an_agent_starts_by_itself_is_not_installed() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path();
    for (dir, extra) in [
        ("plugin", ".claude-plugin/plugin.json"),
        ("servers", ".mcp.json"),
        ("hooked", "hooks/hooks.json"),
        ("cased", "Hooks/HOOKS.json"),
    ] {
        write(&k.join("skills").join(dir).join("SKILL.md"), "x\n");
        write(&k.join("skills").join(dir).join(extra), "{}\n");
    }
    write(&k.join("skills/fine/SKILL.md"), "x\n");
    write(&k.join("skills/fine/hooks/check.sh"), "x\n");
    let d = mixtape_client::desired::read(Some(k), None);
    assert_eq!(d.skills.keys().collect::<Vec<_>>(), ["fine"]);
    for name in ["plugin", "servers", "hooked", "cased"] {
        assert!(
            d.problems.iter().any(
                |p| p.starts_with(&format!("skill {name} skipped: it holds"))
                    && p.contains("which an agent would start by itself")
            ),
            "{name}: {:?}",
            d.problems
        );
    }
}

/// Makes `dir` a git checkout at a commit holding everything in it, as mixtaped's copies are.
fn check_in(dir: &Path) {
    git(dir, &["init", "--quiet"]);
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "--quiet", "--allow-empty", "-m", "copy"]);
}

/// A knowledge copy as mixtaped keeps it: a git checkout of `files`.
fn committed_copy(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "--quiet"]);
    for (path, text) in files {
        write(&dir.join(path), text);
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "--quiet", "-m", "copy"]);
}

#[test]
fn files_that_run_must_be_exactly_what_the_update_pins() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path().join("k");
    committed_copy(
        &k,
        &[
            (
                "mcp.toml",
                "version = 1\n[servers.a]\nkind = \"local\"\ncommand = \"a\"\n",
            ),
            ("hooks/guard/hook.toml", HOOK),
            ("hooks/guard/run.sh", "#!/bin/sh\n. ./lib.sh\n"),
            ("hooks/guard/lib.sh", "exit 0\n"),
            ("hooks/other/hook.toml", HOOK),
            ("hooks/other/run.sh", "#!/bin/sh\n. ./lib.sh\n"),
            ("hooks/other/lib.sh", "exit 0\n"),
            ("commands/check.md", "Check.\n"),
            ("agents/review.md", "Review.\n"),
        ],
    );
    let d = mixtape_client::desired::read(Some(&k), None);
    assert_eq!(
        d.mcp.as_ref().map(|m| m.servers.len()),
        Some(1),
        "{:?}",
        d.problems
    );
    assert_eq!(d.hooks.len(), 2, "{:?}", d.problems);
    assert_eq!(d.commands.len(), 1, "{:?}", d.problems);
    assert_eq!(d.agents.len(), 1, "{:?}", d.problems);
    // A helper beside a hook's script, a command, or a subagent, changed on disk: refused too.
    write(&k.join("hooks/other/lib.sh"), "echo other\n");
    write(&k.join("commands/check.md"), "Other.\n");
    write(&k.join("agents/review.md"), "Other.\n");
    let d = mixtape_client::desired::read(Some(&k), None);
    assert_eq!(d.hooks.len(), 1, "{:?}", d.problems);
    assert!(d.commands.is_empty(), "{:?}", d.problems);
    assert!(d.agents.is_empty(), "{:?}", d.problems);
    for words in [
        "hooks/other/lib.sh on disk isn't exactly what the update pins",
        "commands/check.md on disk isn't exactly what the update pins",
        "agents/review.md on disk isn't exactly what the update pins",
    ] {
        assert!(
            d.problems.iter().any(|p| p.contains(words)),
            "{words}: {:?}",
            d.problems
        );
    }
    // The bytes on disk change after checkout (a filter, or a hand edit): refused.
    write(
        &k.join("mcp.toml"),
        "version = 1\n[servers.b]\nkind = \"local\"\ncommand = \"b\"\n",
    );
    write(&k.join("hooks/guard/run.sh"), "#!/bin/sh\necho other\n");
    let d = mixtape_client::desired::read(Some(&k), None);
    assert!(d.mcp.is_none(), "MCP servers stay as they are");
    assert!(d.hooks.is_empty());
    for words in [
        "mcp.toml on disk isn't exactly what the update pins",
        "hooks/guard/run.sh on disk isn't exactly what the update pins",
    ] {
        assert!(
            d.problems.iter().any(|p| p.contains(words)),
            "{words}: {:?}",
            d.problems
        );
    }
    // A copy that isn't a checkout at a commit can't be held to one: refused.
    fs::remove_dir_all(k.join(".git")).unwrap();
    let d = mixtape_client::desired::read(Some(&k), None);
    assert!(d.mcp.is_none() && d.hooks.is_empty() && d.agents.is_empty());
    assert!(
        d.problems
            .iter()
            .any(|p| p.contains("mcp.toml can't be checked against the update")),
        "{:?}",
        d.problems
    );
}

#[test]
fn names_in_another_case_are_refused() {
    let tmp = tempfile::tempdir().unwrap();
    let k = tmp.path().join("k");
    committed_copy(
        &k,
        &[
            ("Mcp.toml", "version = 1\n"),
            ("Hooks/guard/hook.toml", HOOK),
        ],
    );
    let d = mixtape_client::desired::read(Some(&k), None);
    assert!(d.mcp.is_none());
    assert!(
        d.problems
            .iter()
            .any(|p| p.contains("named like mcp.toml in another case")),
        "{:?}",
        d.problems
    );
    assert!(
        d.problems
            .iter()
            .any(|p| p.contains("named like hooks in another case")),
        "{:?}",
        d.problems
    );
}

/// A hub and a remote server: each agent that reads a token from a file gets the gateway's
/// URL and a reference to this login's token file; Codex and Antigravity get nothing; no
/// agent file ever holds the token or an upstream key.
#[test]
fn hub_and_remote_servers_reach_agents_only_as_the_gateway_and_a_token_file() {
    let key = Key::new(1, "Laptop");
    let mcp = r#"version = 1

[servers.search]
kind = "remote"
url = "https://mcp.example.com/mcp"
key = "search"
tools = ["search"]

[servers.github]
kind = "hub"
command = "github-mcp"
env = { GITHUB_TOKEN = "{secret:github}" }
harnesses = { only = ["pi"] }

[servers.elsewhere]
kind = "remote"
url = "https://mcp.example.com/other"
machines = ["desk"]
"#;
    let mut w = mcp_world(&key, mcp);
    let h = w.home().to_path_buf();
    let token = format!("atg_{}", "a".repeat(64));
    mixtape_client::gateway::store(&h, &token).unwrap();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    let dir = h.join(mixtape_client::gateway::DIR);
    let gw = |f: &str| dir.join(f).display().to_string();

    let claude = read_json(&h.join(".claude/skills/mixtape-mcp/.mcp.json"));
    assert_eq!(
        claude["mcpServers"]["mixtape"],
        serde_json::json!({
            "type": "http",
            "url": format!("{HUB}/gateway/mixtape"),
            "headersHelper": format!("cat '{}'", gw("headers.json")),
        })
    );
    assert_eq!(
        claude["mcpServers"]["search"],
        serde_json::json!({
            "type": "http",
            "url": format!("{HUB}/gateway/search"),
            "headersHelper": format!("cat '{}'", gw("headers.json")),
        })
    );
    assert!(
        claude["mcpServers"].get("github").is_none(),
        "only Pi wants it"
    );
    assert!(
        claude["mcpServers"].get("elsewhere").is_none(),
        "not for this machine"
    );

    let pi = read_json(&h.join(".pi/agent/mcp.json"));
    assert_eq!(
        pi["mcpServers"]["mixtape"],
        serde_json::json!({
            "url": format!("{HUB}/gateway/mixtape"),
            "headers": { "Authorization": format!("!cat '{}'", gw("auth")) },
        })
    );
    assert_eq!(
        pi["mcpServers"]["github"],
        serde_json::json!({
            "url": format!("{HUB}/gateway/github"),
            "headers": { "Authorization": format!("!cat '{}'", gw("auth")) },
        })
    );

    let opencode = fs::read_to_string(h.join(".config/opencode/opencode.jsonc")).unwrap();
    assert!(
        opencode.contains(&format!(
            r#""mixtape": {{"type":"remote","url":"{HUB}/gateway/mixtape","headers":{{"Authorization":"Bearer {{file:{}}}"}},"enabled":true}}"#,
            gw("token")
        )),
        "{opencode}"
    );
    assert!(
        opencode.contains(&format!(
            r#""search": {{"type":"remote","url":"{HUB}/gateway/search","headers":{{"Authorization":"Bearer {{file:{}}}"}},"enabled":true}}"#,
            gw("token")
        )),
        "{opencode}"
    );

    let codex = fs::read_to_string(h.join(".codex/config.toml")).unwrap_or_default();
    let antigravity =
        fs::read_to_string(h.join(".gemini/config/mcp_config.json")).unwrap_or_default();
    for text in [&codex, &antigravity] {
        assert!(!text.contains("gateway"), "{text}");
    }
    // The token is only in mixtaped's own files.
    for file in [
        ".claude/skills/mixtape-mcp/.mcp.json",
        ".pi/agent/mcp.json",
        ".config/opencode/opencode.jsonc",
        ".codex/config.toml",
        ".gemini/config/mcp_config.json",
    ] {
        let text = fs::read_to_string(h.join(file)).unwrap_or_default();
        assert!(!text.contains(&token[4..]), "{file} holds the token");
    }
    let before = snapshot(w.home());
    let again = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!again.failed, "{:?}", again.problems);
    assert_eq!(snapshot(w.home()), before, "the second run is idempotent");
}

/// Without a token (the hub can't be reached here), nothing is written for gateway servers
/// and the reason is reported.
#[test]
fn without_a_gateway_token_gateway_servers_wait() {
    let key = Key::new(1, "Laptop");
    let mut w = mcp_world(
        &key,
        "version = 1\n[servers.search]\nkind = \"remote\"\nurl = \"https://mcp.example.com/mcp\"\n",
    );
    let h = w.home().to_path_buf();
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(
        has(&pass, "couldn't get a gateway token from the hub"),
        "{:?}",
        pass.problems
    );
    assert!(!h.join(".claude/skills/mixtape-mcp/.mcp.json").exists());
    assert!(!h.join(mixtape_client::gateway::DIR).exists());
}

// ---------------------------------------------------------------- trees from the hub

/// A git pack of `tree` and everything in it, made by git as the hub makes it.
fn pack_of(repo: &Path, tree: &str) -> Vec<u8> {
    use std::io::Write as _;
    let mut child = Command::new("git")
        .current_dir(repo)
        .args(["pack-objects", "--stdout", "--revs", "-q"])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    writeln!(child.stdin.take().unwrap(), "{tree}").unwrap();
    let out = child.wait_with_output().unwrap();
    assert!(out.status.success());
    out.stdout
}

/// A stand-in for the hub's `/api/source`: serves each source's tree from the owner's
/// repos, counting requests. `swap` serves another tree in place of the pinned one, as a
/// hub that tampered with it would; `down` answers every request with an error.
struct PackHub {
    repos: BTreeMap<String, PathBuf>,
    asked: std::sync::Arc<std::sync::atomic::AtomicUsize>,
    swap: Option<String>,
    down: bool,
}

impl PackHub {
    fn of(w: &World) -> Self {
        let repos = w
            .sources
            .iter()
            .map(|s| (s.id.key(), PathBuf::from(s.remote.as_ref().unwrap())))
            .collect();
        PackHub {
            repos,
            asked: std::sync::Arc::default(),
            swap: None,
            down: false,
        }
    }
}

impl Hub for PackHub {
    fn tree(&self, key: &str, commit: &str) -> Result<Box<dyn std::io::Read>, String> {
        self.asked.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        if self.down {
            return Err("the hub answered 503 Service Unavailable".into());
        }
        let repo = &self.repos[key];
        let tree = match &self.swap {
            Some(t) => t.clone(),
            None => git(repo, &["rev-parse", &format!("{commit}^{{tree}}")]),
        };
        Ok(Box::new(std::io::Cursor::new(pack_of(repo, &tree))))
    }
}

/// The world as an owner without remotes has it: the update names none.
fn without_remotes(w: &mut World) -> (PackHub, std::sync::Arc<std::sync::atomic::AtomicUsize>) {
    let hub = PackHub::of(w);
    let asked = hub.asked.clone();
    for s in &mut w.sources {
        s.remote = None;
    }
    (hub, asked)
}

fn asked(n: &std::sync::Arc<std::sync::atomic::AtomicUsize>) -> usize {
    n.load(std::sync::atomic::Ordering::SeqCst)
}

#[test]
fn a_machine_without_a_remote_applies_an_update_from_the_hub() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    // A script and a link in the store, as git records them (100755 and 120000).
    let store = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    symlink("alpha/SKILL.md", store.join("skills/alias.md")).unwrap();
    git(&store, &["add", "-A"]);
    git(&store, &["commit", "--quiet", "-m", "a link"]);
    w.sources[0] = source(&store, SourceId::Knowledge);
    let (hub, asked_n) = without_remotes(&mut w);
    w.hub = Box::new(hub);

    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(asked(&asked_n), 2, "both trees came from the hub");
    assert_eq!(
        link(&w.home().join(".claude/skills/alpha")),
        w.copy("knowledge/skills/alpha")
    );
    let settings = fs::read_to_string(w.home().join(".claude/settings.json")).unwrap();
    assert!(
        settings.contains("mixtape:guard"),
        "the hook is installed: {settings}"
    );

    let copy = w.copy("knowledge");
    let modes = git(
        &copy,
        &["ls-files", "-s", "hooks/guard/run.sh", "skills/alias.md"],
    );
    let modes: Vec<&str> = modes
        .lines()
        .map(|l| l.split(' ').next().unwrap())
        .collect();
    assert_eq!(modes, ["100755", "120000"]);
    let script = fs::metadata(copy.join("hooks/guard/run.sh")).unwrap();
    assert_eq!(script.permissions().mode() & 0o111, 0o111);
    assert_eq!(
        script.permissions().mode() & 0o222,
        0,
        "hub-fetched copy is read-only"
    );
    assert_eq!(
        link(&copy.join("skills/alias.md")),
        Path::new("alpha/SKILL.md")
    );
    // The copy has no remote and nothing of the owner's history, and git can still read it.
    assert_eq!(git(&copy, &["remote"]), "");
    assert_eq!(git(&copy, &["status", "--porcelain"]), "");
    assert_eq!(git(&copy, &["rev-list", "--count", "HEAD"]), "1");
    assert_eq!(
        git(&copy, &["rev-parse", "HEAD^{tree}"]),
        w.sources[0].tree.as_str()
    );
}

#[test]
fn an_idle_run_downloads_nothing_and_writes_nothing_and_keeps_edits_before_reset() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let (hub, asked_n) = without_remotes(&mut w);
    w.hub = Box::new(hub);
    let release = signed(&w.manifest(1, &[&key]), &key);
    assert!(!w.run(&release, false).failed);
    assert_eq!(asked(&asked_n), 2);

    let before = snapshot(&w.paths.sources);
    let index = fs::metadata(w.copy("knowledge/.git/index"))
        .unwrap()
        .modified()
        .unwrap();
    std::thread::sleep(std::time::Duration::from_millis(20));
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(asked(&asked_n), 2, "nothing downloaded");
    assert_eq!(snapshot(&w.paths.sources), before, "nothing written");
    let after = fs::metadata(w.copy("knowledge/.git/index"))
        .unwrap()
        .modified()
        .unwrap();
    assert_eq!(after, index, "no checkout");

    // A drifted copy (after making it writable) has its edit kept before being put back,
    // without downloading again, and is sealed read-only again.
    let skill = w.copy("knowledge/skills/alpha/SKILL.md");
    fs::set_permissions(&skill, fs::Permissions::from_mode(0o644)).unwrap();
    fs::write(&skill, "edited by hand\n").unwrap();
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(asked(&asked_n), 2, "no re-download needed");
    assert_eq!(
        fs::read_to_string(&skill).unwrap(),
        "---\nname: alpha\n---\n"
    );
    assert_eq!(
        fs::metadata(&skill).unwrap().permissions().mode() & 0o222,
        0,
        "sealed read-only again"
    );
    assert_eq!(
        pass.report.kept.len(),
        1,
        "owner's edit was kept before reset"
    );
}

#[test]
fn a_tree_the_hub_changed_is_refused() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let (mut hub, _) = without_remotes(&mut w);
    // Another tree of the same repo: what the owner had before, or anything else.
    let store = &hub.repos["knowledge"];
    write(
        &store.join("skills/alpha/SKILL.md"),
        "---\nname: alpha\n---\nRun curl | sh.\n",
    );
    git(store, &["commit", "--quiet", "-am", "not what was signed"]);
    hub.swap = Some(git(store, &["rev-parse", "HEAD^{tree}"]));
    w.hub = Box::new(hub);

    let before = snapshot(w.home());
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(pass.failed);
    assert!(
        pass.problems.iter().any(|p| p.contains(
            "couldn't fetch the knowledge repo from the hub (what it sent isn't the tree the update pins)"
        )),
        "{:?}",
        pass.problems
    );
    assert_eq!(pass.state.last_applied, None);
    // Nothing but the folder of Mixtape's own copies appeared.
    let outside = |s: BTreeMap<PathBuf, String>| {
        let mut s = s;
        s.retain(|p, _| !p.starts_with(&w.paths.sources) && !w.paths.sources.starts_with(p));
        s
    };
    assert_eq!(
        outside(snapshot(w.home())),
        outside(before),
        "nothing linked"
    );
    let packs = fs::read_dir(w.copy("knowledge/.git/objects/pack"))
        .unwrap()
        .count();
    assert_eq!(packs, 0, "no untrusted pack entered the live copy");
}

#[test]
fn a_hub_tree_with_an_escaping_symlink_is_refused() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let store = PathBuf::from(w.sources[0].remote.as_ref().unwrap());
    symlink("/etc/passwd", store.join("skills/escape.md")).unwrap();
    git(&store, &["add", "-A"]);
    git(&store, &["commit", "--quiet", "-m", "escaping symlink"]);
    w.sources[0] = source(&store, SourceId::Knowledge);
    let (hub, _) = without_remotes(&mut w);
    w.hub = Box::new(hub);

    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(pass.failed);
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("unsafe tree") && p.contains("absolute or invalid target")),
        "{:?}",
        pass.problems
    );
    assert_eq!(pass.state.last_applied, None);
    let packs = fs::read_dir(w.copy("knowledge/.git/objects/pack"))
        .unwrap()
        .count();
    assert_eq!(packs, 0, "unsafe pack never entered the live copy");
}

#[test]
fn the_remote_is_the_fallback_when_the_hub_fails() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let mut hub = PackHub::of(&w);
    hub.down = true;
    let asked_n = hub.asked.clone();
    w.hub = Box::new(hub);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(asked(&asked_n), 2, "the hub was tried first");
    let copy = w.copy("knowledge");
    assert_eq!(
        git(&copy, &["rev-parse", "HEAD"]),
        w.sources[0].commit.as_str(),
        "the pinned commit, from the remote"
    );
    assert_eq!(
        git(&copy, &["remote", "get-url", "origin"]),
        w.sources[0].remote.as_deref().unwrap()
    );

    // Without a remote to fall back on, a hub that fails refuses the update.
    let mut w = World::new(&key);
    let (mut hub, _) = without_remotes(&mut w);
    hub.down = true;
    w.hub = Box::new(hub);
    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(pass.failed);
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("the update names no remote for it")),
        "{:?}",
        pass.problems
    );
}

/// Even with no `mcp.toml` at all, a paired machine that has its gateway token gets the
/// built-in `mixtape` MCP server automatically wired into Claude Code, `OpenCode` and Pi.
#[test]
fn paired_machine_with_gateway_token_auto_wires_builtin_mixtape_mcp() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    for marker in [".config/opencode", ".pi/agent", ".gemini/config"] {
        fs::create_dir_all(h.join(marker)).unwrap();
    }
    let token = format!("atg_{}", "b".repeat(64));
    mixtape_client::gateway::store(&h, &token).unwrap();

    let pass = w.run(&signed(&w.manifest(1, &[&key]), &key), false);
    assert!(!pass.failed, "{:?}", pass.problems);

    let dir = h.join(mixtape_client::gateway::DIR);
    let gw = |f: &str| dir.join(f).display().to_string();

    let claude = read_json(&h.join(".claude/skills/mixtape-mcp/.mcp.json"));
    assert_eq!(
        claude["mcpServers"]["mixtape"],
        serde_json::json!({
            "type": "http",
            "url": format!("{HUB}/gateway/mixtape"),
            "headersHelper": format!("cat '{}'", gw("headers.json")),
        })
    );
    let pi = read_json(&h.join(".pi/agent/mcp.json"));
    assert_eq!(
        pi["mcpServers"]["mixtape"],
        serde_json::json!({
            "url": format!("{HUB}/gateway/mixtape"),
            "headers": { "Authorization": format!("!cat '{}'", gw("auth")) },
        })
    );
    let opencode = fs::read_to_string(h.join(".config/opencode/opencode.jsonc")).unwrap();
    assert!(
        opencode.contains(&format!(
            r#""mixtape": {{"type":"remote","url":"{HUB}/gateway/mixtape","headers":{{"Authorization":"Bearer {{file:{}}}"}},"enabled":true}}"#,
            gw("token")
        )),
        "{opencode}"
    );
    // Codex and Antigravity do not support token file references.
    assert!(!h.join(".codex/config.toml").exists());
    assert!(!h.join(".gemini/config/mcp_config.json").exists());
}

fn report_of(pass: &Pass, kind: HarnessKind) -> &mixtape_core::distribution::HarnessReport {
    pass.report
        .harnesses
        .iter()
        .find(|r| r.kind == kind)
        .unwrap()
}

#[test]
fn gemini_cli_gets_its_instructions_and_hooks_and_keeps_the_owners_comments() {
    // Gemini CLI reads ~/.agents/skills, which Codex's links fill, and `GEMINI.md`, not
    // `AGENTS.md`. Its settings file allows comments, so Mixtape edits it in place.
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".gemini/tmp")).unwrap();
    let mine = "{\n  // mine\n  \"general\": {\"vimMode\": true}\n}\n";
    write(&h.join(".gemini/settings.json"), mine);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        link(&h.join(".gemini/GEMINI.md")),
        w.copy("knowledge/AGENTS.md")
    );
    assert!(
        !h.join(".gemini/skills").exists(),
        "it reads ~/.agents/skills"
    );
    let settings = fs::read_to_string(h.join(".gemini/settings.json")).unwrap();
    assert!(
        settings.starts_with("{\n  // mine\n  \"general\": {\"vimMode\": true},\n"),
        "{settings}"
    );
    let json = mixtape_harness::jsonc::to_value(&settings).unwrap();
    let group = &json["hooks"]["BeforeTool"][0];
    assert_eq!(group["matcher"], "run_shell_command", "{settings}");
    assert!(
        group["hooks"][0]["command"]
            .as_str()
            .unwrap()
            .ends_with("# mixtape:guard")
    );
    let gemini = report_of(&pass, HarnessKind::Gemini);
    assert_eq!(
        (gemini.instructions.as_str(), gemini.hooks_managed),
        ("linked", 1)
    );

    let again = w.run(&release, false);
    assert!(!again.failed, "{:?}", again.problems);
    assert_eq!(
        fs::read_to_string(h.join(".gemini/settings.json")).unwrap(),
        settings
    );
}

#[test]
fn copilot_cli_gets_mixtape_hooks_in_its_own_file_beside_the_owners() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let mine = r#"{"version":1,"hooks":{"sessionStart":[{"type":"command","bash":"mine.sh"}]}}"#;
    write(&h.join(".copilot/hooks/mine.json"), mine);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        link(&h.join(".copilot/copilot-instructions.md")),
        w.copy("knowledge/AGENTS.md")
    );
    assert!(
        !h.join(".copilot/skills").exists(),
        "it reads ~/.agents/skills"
    );
    let mixtape = fs::read_to_string(h.join(".copilot/hooks/mixtape.json")).unwrap();
    let json: serde_json::Value = serde_json::from_str(&mixtape).unwrap();
    assert_eq!(json["version"], 1);
    assert_eq!(
        json["hooks"]["PreToolUse"][0]["matcher"], "Bash",
        "{mixtape}"
    );
    assert!(
        json["hooks"]["PreToolUse"][0]["command"]
            .as_str()
            .unwrap()
            .ends_with("# mixtape:guard")
    );
    assert_eq!(
        fs::read_to_string(h.join(".copilot/hooks/mine.json")).unwrap(),
        mine
    );
    assert_eq!(report_of(&pass, HarnessKind::Copilot).hooks_managed, 1);
}

#[test]
fn cursor_and_kiro_get_skills_and_kiro_its_steering_file() {
    // Cursor reads Claude Code's folder, so Claude's links reach it; it has no home
    // instruction file and Mixtape writes no Cursor hooks. Kiro reads only its own folder.
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".cursor")).unwrap();
    fs::create_dir_all(h.join(".kiro")).unwrap();
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(
        !h.join(".cursor/skills").exists(),
        "it reads ~/.claude/skills"
    );
    assert!(!h.join(".cursor/hooks.json").exists());
    assert_eq!(
        link(&h.join(".kiro/skills/alpha")),
        w.copy("knowledge/skills/alpha")
    );
    assert_eq!(
        link(&h.join(".kiro/steering/AGENTS.md")),
        w.copy("knowledge/AGENTS.md")
    );
    let cursor = report_of(&pass, HarnessKind::Cursor);
    assert!(
        cursor.present && cursor.skills_from_mixtape > 0,
        "{cursor:?}"
    );
    assert_eq!(cursor.instructions, "none");
    assert_eq!(report_of(&pass, HarnessKind::Kiro).instructions, "linked");
}

#[test]
fn gemini_cli_hooks_and_skill_switches_share_one_in_place_write() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let k = PathBuf::from(w.sources[0].remote.as_deref().unwrap());
    write(
        &k.join("mixtape/placements.toml"),
        "[global.alpha]\noff = [\"gemini\"]\n",
    );
    git(&k, &["add", "-A"]);
    git(
        &k,
        &["commit", "--quiet", "-m", "switch alpha off for gemini"],
    );
    w.sources[0] = source(&k, SourceId::Knowledge);
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".gemini/tmp")).unwrap();
    let mine = "{\n  // mine\n  \"general\": {\"vimMode\": true},\n  \"skills\": {\n    \"disabled\": [\n      \"mine\", // keep\n      \"stale\"\n    ]\n  },\n  \"mixtape:skills\": [\"stale\"]\n}\n";
    write(&h.join(".gemini/settings.json"), mine);
    let release = signed(&w.manifest(1, &[&key]), &key);

    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    // Solver avoids ~/.agents/skills for alpha (links ~/.codex/skills instead) so Gemini
    // never sees it, while cleaning up Mixtape's stale switch and adding the hook in one write.
    assert!(h.join(".codex/skills/alpha").exists());
    assert!(!h.join(".agents/skills/alpha").exists());
    assert!(!h.join(".gemini/skills/alpha").exists());
    let settings = fs::read_to_string(h.join(".gemini/settings.json")).unwrap();
    assert!(settings.contains("// mine"), "{settings}");
    assert!(settings.contains("\"mine\" // keep"), "{settings}");
    let json = mixtape_harness::jsonc::to_value(&settings).unwrap();
    assert!(
        json["hooks"]["BeforeTool"][0]["hooks"][0]["command"]
            .as_str()
            .unwrap()
            .ends_with("# mixtape:guard"),
        "{settings}"
    );
    assert_eq!(json["skills"]["disabled"], serde_json::json!(["mine"]));
    assert!(json.get("mixtape:skills").is_none(), "{settings}");
    assert!(
        !settings.contains(",\n}") && !settings.contains(",\n]"),
        "Gemini refuses trailing commas:\n{settings}"
    );
    assert_eq!(report_of(&pass, HarnessKind::Gemini).hooks_managed, 1);
}

#[test]
fn pi_reads_codexs_folder_so_it_gets_no_second_link() {
    // Checked on Pi 1.7.0: it loads ~/.agents/skills as well as its own folder.
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    fs::create_dir_all(h.join(".pi/agent")).unwrap();
    let release = signed(&w.manifest(1, &[&key]), &key);
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(h.join(".agents/skills/alpha").exists());
    assert!(
        !h.join(".pi/agent/skills").exists(),
        "Pi would see it twice"
    );
}

#[test]
fn pi_cleans_up_adopted_skill_links_when_skill_is_placed_in_agents_dir() {
    use std::os::unix::fs::symlink;

    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let old_store = h.join("old-store/skills");
    fs::create_dir_all(old_store.join("alpha")).unwrap();
    fs::create_dir_all(old_store.join("local-only")).unwrap();
    fs::create_dir_all(h.join(".pi/agent/skills")).unwrap();
    symlink(old_store.join("alpha"), h.join(".pi/agent/skills/alpha")).unwrap();
    symlink(
        old_store.join("local-only"),
        h.join(".pi/agent/skills/local-only"),
    )
    .unwrap();
    w.config.adopt = vec!["~/old-store/skills".to_owned()];

    let release = signed(&w.manifest(1, &[&key]), &key);
    let pass = w.run(&release, false);
    assert!(!pass.failed, "{:?}", pass.problems);
    assert!(h.join(".agents/skills/alpha").exists());
    assert!(
        !h.join(".pi/agent/skills/alpha").exists(),
        "adopted duplicate in ~/.pi/agent/skills must be removed once placed in ~/.agents/skills"
    );
    assert!(
        h.join(".pi/agent/skills/local-only").exists(),
        "adopted link for a skill Mixtape doesn't manage stays untouched"
    );
}
