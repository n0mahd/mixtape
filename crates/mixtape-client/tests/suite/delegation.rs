//! End-to-end client-side cryptographic enforcement tests for passkey delegation:
//! expiry, key-rotation freeze, mxtp-build freeze, revocation epochs, unsynchronized clock
//! gating, and clean refusal of retired pre-0108 routine-only delegations.

use std::path::Path;

use ed25519_dalek::{Signer as _, SigningKey};
use mixtape_client::pass::{self, Fetched};
use mixtape_client::sources::NoHub;
use mixtape_core::kernel::TreeHash;
use mixtape_core::release::{
    CommitId, DelegatedSignature, DelegationScope, Manifest, SignedDelegation, SignedRelease,
    SourceId,
};
use sha2::{Digest as _, Sha256};

use crate::common::{
    HUB, Key, World, commit_file_mode, git, sign_delegated_scoped, signed, snapshot,
};

fn commit_file(dir: &Path, rel: &str, content: &str) {
    commit_file_mode(dir, rel, content, None);
}

const NOW: u64 = 1_700_000_000;

fn delegate_key(seed: u8) -> SigningKey {
    SigningKey::from_bytes(&[seed; 32])
}

fn sign_delegated(
    manifest: &Manifest,
    owner: &Key,
    delegate: &SigningKey,
    issued_at: u64,
    expires_at: u64,
) -> SignedRelease {
    sign_delegated_scoped(
        manifest,
        owner,
        delegate,
        issued_at,
        Some(expires_at),
        DelegationScope::Full,
    )
}

fn run_at(w: &mut World, release: &SignedRelease, now: u64) -> pass::Pass {
    w.run_at(release, now)
}

fn refresh_knowledge_source(w: &mut World) {
    let k = w.knowledge_remote();
    let commit = git(&k, &["rev-parse", "HEAD"]);
    let tree = git(&k, &["rev-parse", "HEAD^{tree}"]);
    let src = w
        .sources
        .iter_mut()
        .find(|s| s.id == SourceId::Knowledge)
        .unwrap();
    src.commit = CommitId::new(commit).unwrap();
    src.tree = TreeHash::new(tree).unwrap();
}

/// Applies an initial owner-signed update 1 so the machine is in a clean baseline state.
fn bootstrap_owner_v1() -> (World, Key, SigningKey) {
    let key = Key::new(1, "laptop");
    let mut w = World::new(&key);
    let m1 = Manifest {
        created: NOW,
        ..w.manifest(1, &[&key])
    };
    let r1 = signed(&m1, &key);
    let p1 = run_at(&mut w, &r1, NOW);
    assert!(
        !p1.failed,
        "initial owner release failed: {:?}",
        p1.problems
    );
    assert_eq!(w.state.last_applied, Some(1));
    assert_eq!(w.state.last_projects, m1.projects);
    (w, key, delegate_key(42))
}

/// Captures harness directories, working copy files (excluding `.git`), and state so we
/// can prove a refusal leaves everything untouched.
fn machine_footprint(
    w: &World,
) -> (
    std::collections::BTreeMap<std::path::PathBuf, String>,
    String,
) {
    let mut snap = snapshot(&w.home().join(".claude"));
    for (k, v) in snapshot(&w.home().join(".agents")) {
        snap.insert(k, v);
    }
    let k_copy = w.copy("knowledge");
    if k_copy.exists() {
        for (k, v) in snapshot(&k_copy) {
            if !k.components().any(|c| c.as_os_str() == ".git") {
                snap.insert(k, v);
            }
        }
    }
    let state_json = serde_json::to_string(&w.state).unwrap();
    (snap, state_json)
}

fn assert_delegated_refused(
    w: &mut World,
    rel: &SignedRelease,
    now: u64,
    expected_needle: &str,
    label: &str,
) {
    let before = machine_footprint(w);
    let pass = run_at(w, rel, now);
    assert!(
        pass.failed,
        "{label}: expected delegated release to be refused, but it succeeded! lines: {:?}",
        pass.lines
    );
    let all_problems = pass.problems.join(" | ");
    assert!(
        all_problems.contains(expected_needle),
        "{label}: expected problem containing {expected_needle:?}, got: {all_problems}"
    );
    let after = machine_footprint(w);
    assert_eq!(
        before, after,
        "{label}: refused delegated update modified machine files or state!"
    );
}

#[test]
fn expired_delegation_is_refused() {
    let (mut w, owner, del_key) = bootstrap_owner_v1();
    let k = w.knowledge_remote();
    commit_file(&k, "AGENTS.md", "# Updated\n");
    refresh_knowledge_source(&mut w);

    let m2 = Manifest {
        created: NOW + 100,
        ..w.manifest(2, &[&owner])
    };
    let r2 = sign_delegated(&m2, &owner, &del_key, NOW, NOW + 3600);
    assert_delegated_refused(&mut w, &r2, NOW + 3600, "expired", "expired delegation");
}

#[test]
fn key_rotation_is_refused_under_delegation() {
    let (mut w, owner, del_key) = bootstrap_owner_v1();
    let extra = Key::new(2, "phone");
    let m2 = Manifest {
        created: NOW + 10,
        ..w.manifest(2, &[&owner, &extra])
    };
    let r2 = sign_delegated(&m2, &owner, &del_key, NOW, NOW + 3600);
    assert_delegated_refused(&mut w, &r2, NOW + 10, "owner passkeys", "key rotation");
}

/// Swapping the client binary runs new code on every machine, so a delegated update may
/// never add, change or drop an mxtp build; one that carries the owner-signed builds
/// forward unchanged applies.
#[test]
fn a_change_to_mxtp_builds_is_refused_under_delegation() {
    use mixtape_core::release::ClientBuild;
    let build = |c: char| ClientBuild {
        sha256: c.to_string().repeat(64),
        version: None,
    };
    let key = Key::new(1, "laptop");
    let mut w = World::new(&key);
    let mut m1 = Manifest {
        created: NOW,
        ..w.manifest(1, &[&key])
    };
    m1.client_builds.insert("linux-x86_64".into(), build('a'));
    let p1 = run_at(&mut w, &signed(&m1, &key), NOW);
    assert!(!p1.failed, "{:?}", p1.problems);
    assert_eq!(
        w.state.last_client_builds, m1.client_builds,
        "an owner-signed update's builds are kept as the trusted ones"
    );
    let del_key = delegate_key(42);

    let base = w.manifest(2, &[&key]);
    let changed = |builds: &[(&str, char)]| {
        let mut m = Manifest {
            created: NOW + 10,
            ..base.clone()
        };
        m.client_builds = builds
            .iter()
            .map(|(t, c)| ((*t).to_owned(), build(*c)))
            .collect();
        sign_delegated(&m, &key, &del_key, NOW, NOW + 3600)
    };
    for (label, builds) in [
        ("changed build", vec![("linux-x86_64", 'b')]),
        (
            "added build",
            vec![("linux-x86_64", 'a'), ("macos-aarch64", 'c')],
        ),
        ("removed build", vec![]),
    ] {
        let r2 = changed(&builds);
        assert_delegated_refused(&mut w, &r2, NOW + 10, "changes mxtp client builds", label);
    }

    let r2 = changed(&[("linux-x86_64", 'a')]);
    let p2 = run_at(&mut w, &r2, NOW + 10);
    assert!(!p2.failed, "carried forward unchanged: {:?}", p2.problems);
    assert_eq!(w.state.last_applied, Some(2));
    assert_eq!(w.state.last_client_builds, m1.client_builds);
}

#[test]
fn m4_owner_release_revocation_epoch_rejects_earlier_delegations_on_client() {
    let (mut w, owner, del_key) = bootstrap_owner_v1();
    let k = w.knowledge_remote();

    // Owner update v2 advances delegations_not_before to NOW + 500.
    commit_file(&k, "AGENTS.md", "# Owner update with revocation epoch\n");
    refresh_knowledge_source(&mut w);
    let m2 = Manifest {
        created: NOW + 500,
        delegations_not_before: Some(NOW + 500),
        client_builds: std::collections::BTreeMap::new(),
        ..w.manifest(2, &[&owner])
    };
    let p2 = run_at(&mut w, &signed(&m2, &owner), NOW + 500);
    assert!(!p2.failed, "{:?}", p2.problems);
    assert_eq!(w.state.delegations_not_before, Some(NOW + 500));

    // A delegated update v3 signed under an older (still unexpired!) delegation issued at
    // NOW + 100 MUST be rejected as revoked.
    commit_file(&k, "AGENTS.md", "# Attempt with revoked delegation\n");
    refresh_knowledge_source(&mut w);
    let m3 = Manifest {
        created: NOW + 600,
        ..w.manifest(3, &[&owner])
    };
    let revoked_rel = sign_delegated(&m3, &owner, &del_key, NOW + 100, NOW + 100 + 3600);
    assert_delegated_refused(
        &mut w,
        &revoked_rel,
        NOW + 600,
        "revoked",
        "delegation before delegations_not_before",
    );

    // A fresh delegation issued at NOW + 500 (>= cutoff) succeeds!
    let fresh_rel = sign_delegated(&m3, &owner, &del_key, NOW + 500, NOW + 500 + 3600);
    let p3 = run_at(&mut w, &fresh_rel, NOW + 600);
    assert!(
        !p3.failed,
        "fresh delegation after cutoff should apply: {:?}",
        p3.problems
    );
    assert_eq!(w.state.last_applied, Some(3));
}

#[test]
fn legacy_routine_only_delegation_is_refused_cleanly() {
    let (mut w, owner, del_key) = bootstrap_owner_v1();
    let k = w.knowledge_remote();
    commit_file(&k, "AGENTS.md", "# Legacy routine-only\n");
    refresh_knowledge_source(&mut w);
    let m2 = Manifest {
        created: NOW + 10,
        ..w.manifest(2, &[&owner])
    };
    let m2_bytes = serde_json::to_vec(&m2).unwrap();
    let del_bytes = format!(
        r#"{{"format":1,"hub":"{HUB}","delegate_public_key":"{}","issued_at":{NOW},"expires_at":{},"scope":"routine-only"}}"#,
        mixtape_verify::encode(del_key.verifying_key().as_bytes()),
        NOW + 3600
    )
    .into_bytes();
    let del_digest = mixtape_verify::delegation_challenge(&del_bytes);
    let del_sig = owner.sign(&del_digest);
    let m2_digest: [u8; 32] = Sha256::digest(&m2_bytes).into();
    let ed_sig = del_key.sign(&m2_digest);
    let legacy = SignedRelease::delegated(
        2,
        mixtape_verify::encode(&m2_bytes),
        DelegatedSignature {
            delegation: SignedDelegation {
                bytes: del_bytes,
                signature: del_sig,
            },
            signature: mixtape_verify::encode(&ed_sig.to_bytes()),
        },
    );
    assert_delegated_refused(
        &mut w,
        &legacy,
        NOW + 10,
        "retired routine-only scope",
        "legacy routine-only delegation",
    );
}

fn run_on(
    w: &mut World,
    release: &SignedRelease,
    clock: mixtape_client::clock::Clock,
) -> pass::Pass {
    let p = pass::run_with(
        &w.paths,
        &w.config,
        &w.state,
        Fetched::Release(Box::new(release.clone())),
        &NoHub,
        false,
        clock,
    );
    w.state = p.state.clone();
    p
}

/// A machine whose clock isn't synchronized yet (a Raspberry Pi with no real-time clock,
/// just booted) can't judge a delegation's expiry, so it waits with delegated updates; an
/// owner-signed update still applies, and once the clock is synchronized the delegated
/// one does too.
#[test]
fn an_unsynchronized_clock_refuses_delegated_updates_but_not_owner_signed_ones() {
    use mixtape_client::clock::Clock;
    let (mut w, owner, del_key) = bootstrap_owner_v1();
    let k = w.knowledge_remote();
    commit_file(&k, "AGENTS.md", "# Updated while the clock was off\n");
    refresh_knowledge_source(&mut w);
    let m2 = Manifest {
        created: NOW + 60,
        ..w.manifest(2, &[&owner])
    };
    let delegated = sign_delegated(&m2, &owner, &del_key, NOW, NOW + 3600);
    let off = Clock {
        now: NOW + 60,
        synchronized: || Some(false),
    };

    let before = machine_footprint(&w);
    let p = run_on(&mut w, &delegated, off);
    assert!(p.failed, "{:?}", p.lines);
    assert!(
        p.problems.contains(
            &"refused update 2: this machine's clock isn't synced yet, so it can't check the delegation; waiting for NTP or an owner-signed update"
                .to_owned()
        ),
        "{:?}",
        p.problems
    );
    assert_eq!(before, machine_footprint(&w), "nothing changed");
    assert_eq!(w.state.last_applied, Some(1));

    // The same update signed by the owner applies on the same clock.
    let p = run_on(&mut w, &signed(&m2, &owner), off);
    assert!(!p.failed, "{:?}", p.problems);
    assert_eq!(w.state.last_applied, Some(2));

    // With the clock synchronized, a delegated update applies again.
    commit_file(&k, "AGENTS.md", "# Updated once the clock was right\n");
    refresh_knowledge_source(&mut w);
    let m3 = Manifest {
        created: NOW + 120,
        ..w.manifest(3, &[&owner])
    };
    let delegated = sign_delegated(&m3, &owner, &del_key, NOW, NOW + 3600);
    let p = run_on(
        &mut w,
        &delegated,
        Clock {
            now: NOW + 120,
            synchronized: || Some(true),
        },
    );
    assert!(!p.failed, "{:?}", p.problems);
    assert_eq!(w.state.last_applied, Some(3));

    // A never-expiring delegation has no expiry to judge, so it applies even while the
    // clock is unsynchronized.
    commit_file(
        &k,
        "AGENTS.md",
        "# Updated under never-expiring delegation\n",
    );
    refresh_knowledge_source(&mut w);
    let m4 = Manifest {
        created: NOW + 180,
        ..w.manifest(4, &[&owner])
    };
    let never_expiring =
        sign_delegated_scoped(&m4, &owner, &del_key, NOW, None, DelegationScope::Full);
    let p = run_on(
        &mut w,
        &never_expiring,
        Clock {
            now: NOW + 180,
            synchronized: || Some(false),
        },
    );
    assert!(!p.failed, "{:?}", p.problems);
    assert_eq!(w.state.last_applied, Some(4));
}
