//! The keystore against a real folder: round trips, what is on disk, permissions and
//! backups.

mod common;

use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;

use common::{
    LEGACY_X25519_PK, LEGACY_X25519_SK, assert_legacy_age, assert_pq_age, contains,
    generate_pq_identity, get_key, legacy_identity_file, mode, open_ks, open_legacy_ks, secret,
};
use mixtape_keystore::{BackupTo, Keystore, KeystoreError, RestoreWith, Secret};

const KEY: &str = "test-key-not-real-0001";
const OTHER: &str = "test-key-not-real-0002";
const THIRD: &str = "test-key-not-real-0003";

/// Every file under `dir`, read as bytes.
fn all_bytes(dir: &Path) -> Vec<(String, Vec<u8>)> {
    std::fs::read_dir(dir)
        .unwrap()
        .map(|e| {
            let p = e.unwrap().path();
            (p.display().to_string(), std::fs::read(&p).unwrap())
        })
        .collect()
}

#[test]
fn a_key_round_trips_and_can_be_replaced_and_removed() {
    let (tmp, ks) = open_ks();
    assert!(ks.get("search").unwrap().is_none());
    ks.set("search", &secret(KEY)).unwrap();
    assert_eq!(get_key(&ks, "search"), KEY);
    ks.set("search", &secret(OTHER)).unwrap();
    assert_eq!(get_key(&ks, "search"), OTHER);
    ks.set("github.token", &secret(KEY)).unwrap();
    assert_eq!(ks.names().unwrap(), ["github.token", "search"]);
    assert!(ks.has("search"));
    assert!(ks.remove("search").unwrap());
    assert!(!ks.remove("search").unwrap());
    assert_eq!(ks.names().unwrap(), ["github.token"]);

    // A second handle (the CLI while the hub runs) reads the same keys.
    let again = Keystore::open(tmp.path()).unwrap();
    assert_eq!(get_key(&again, "github.token"), KEY);
}

#[test]
fn files_on_disk_never_hold_the_plaintext() {
    let (_tmp, ks) = open_ks();
    ks.set("search", &secret(KEY)).unwrap();
    for (path, bytes) in all_bytes(ks.dir()) {
        assert!(
            !contains(&bytes, KEY.as_bytes()),
            "{path} holds the key in plain text"
        );
    }
    let file = std::fs::read(ks.dir().join("search.age")).unwrap();
    assert!(file.starts_with(b"age-encryption.org/v1\n"));
}

#[test]
fn the_folder_and_every_file_are_private() {
    let (tmp, ks) = open_ks();
    ks.set("search", &secret(KEY)).unwrap();
    assert_eq!(mode(ks.dir()), 0o700);
    assert_eq!(mode(&ks.dir().join("identity.txt")), 0o600);
    assert_eq!(mode(&ks.dir().join("search.age")), 0o600);

    // A folder or identity someone opened up is closed again when the hub opens it.
    std::fs::set_permissions(ks.dir(), std::fs::Permissions::from_mode(0o755)).unwrap();
    std::fs::set_permissions(
        ks.dir().join("identity.txt"),
        std::fs::Permissions::from_mode(0o644),
    )
    .unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    assert_eq!(mode(ks.dir()), 0o700);
    assert_eq!(mode(&ks.dir().join("identity.txt")), 0o600);
}

#[test]
fn names_must_be_plain_and_values_one_line() {
    let (_tmp, ks) = open_ks();
    for bad in [
        "",
        "../x",
        "a/b",
        ".hidden",
        "Upper",
        "identity.txt/..",
        &"x".repeat(65),
    ] {
        assert!(
            matches!(ks.set(bad, &secret(KEY)), Err(KeystoreError::BadName)),
            "{bad:?} was taken"
        );
    }
    assert!(matches!(
        ks.set("ghp_000000000000000000000000000000000000", &secret(KEY)),
        Err(KeystoreError::NameLooksLikeKey)
    ));
    for bad in ["", "two\nlines", "nul\0"] {
        assert!(matches!(
            ks.set("ok", &secret(bad)),
            Err(KeystoreError::BadValue)
        ));
    }
    // The identity file is never listed as a key.
    ks.set("ok", &secret(KEY)).unwrap();
    assert_eq!(ks.names().unwrap(), ["ok"]);
}

#[test]
fn errors_never_carry_the_value() {
    let (_tmp, ks) = open_ks();
    let e = ks.set("ok", &secret(&format!("{KEY}\n"))).unwrap_err();
    assert!(!e.to_string().contains(KEY));
    assert!(!format!("{e:?}").contains(KEY));
}

#[test]
fn a_passphrase_backup_restores_on_another_hub() {
    let (_a, from) = open_ks();
    from.set("search", &secret(KEY)).unwrap();
    from.set("github", &secret(OTHER)).unwrap();
    let (bundle, count) = from
        .export(&BackupTo::Passphrase(secret("correct horse battery")))
        .unwrap();
    assert_eq!(count, 2);
    assert!(!contains(&bundle, KEY.as_bytes()) && !contains(&bundle, OTHER.as_bytes()));

    let (_b, to) = open_ks();
    assert!(matches!(
        to.restore(&bundle, &RestoreWith::Passphrase(secret("wrong"))),
        Err(KeystoreError::WrongBackupKey)
    ));
    let names = to
        .restore(
            &bundle,
            &RestoreWith::Passphrase(secret("correct horse battery")),
        )
        .unwrap();
    assert_eq!(names, ["github", "search"]);
    assert_eq!(get_key(&to, "search"), KEY);
    assert_eq!(get_key(&to, "github"), OTHER);
    // The new hub has its own identity: the restored files aren't copies of the old ones.
    assert_ne!(
        std::fs::read(from.dir().join("identity.txt")).unwrap(),
        std::fs::read(to.dir().join("identity.txt")).unwrap()
    );
}

#[test]
fn a_recipient_backup_opens_only_with_that_identity() {
    let (_a, from) = open_ks();
    from.set("search", &secret(KEY)).unwrap();

    // The owner's own age identity, kept offline.
    let (identity_text, recipient) = generate_pq_identity();

    assert!(matches!(
        from.export(&BackupTo::Recipient("age1notarecipient".into())),
        Err(KeystoreError::BadRecipient)
    ));
    let (bundle, _) = from.export(&BackupTo::Recipient(recipient)).unwrap();

    let (_b, to) = open_ks();
    // This hub's own identity doesn't open it.
    let wrong = std::fs::read_to_string(from.dir().join("identity.txt")).unwrap();
    assert!(
        to.restore(&bundle, &RestoreWith::Identity(secret(&wrong)))
            .is_err()
    );
    to.restore(&bundle, &RestoreWith::Identity(secret(&identity_text)))
        .unwrap();
    assert_eq!(get_key(&to, "search"), KEY);
}

#[test]
fn an_empty_keystore_exports_and_a_stranger_file_is_refused() {
    let (_tmp, ks) = open_ks();
    assert!(matches!(
        ks.export(&BackupTo::Passphrase(secret(""))),
        Err(KeystoreError::EmptyPassphrase)
    ));
    let (bundle, count) = ks.export(&BackupTo::Passphrase(secret("pw"))).unwrap();
    assert_eq!(count, 0);
    let restored = ks
        .restore(&bundle, &RestoreWith::Passphrase(secret("pw")))
        .unwrap();
    assert_eq!(restored, Vec::<String>::new());
    assert!(
        ks.restore(b"not age at all", &RestoreWith::Passphrase(secret("pw")))
            .is_err()
    );
}

#[test]
fn a_new_keystore_uses_hybrid_post_quantum_identity() {
    let (_tmp, ks) = open_ks();
    assert!(ks.is_post_quantum().unwrap());
    // Brand-new keystore with no identity.txt yet is a no-op to upgrade.
    assert!(!ks.upgrade_to_post_quantum().unwrap());

    ks.set("search", &secret(KEY)).unwrap();
    assert!(ks.is_post_quantum().unwrap());
    assert!(!ks.upgrade_to_post_quantum().unwrap());

    let id_text = std::fs::read_to_string(ks.dir().join("identity.txt")).unwrap();
    assert!(id_text.contains("# public key: age1pq1"));
    assert!(id_text.contains("AGE-SECRET-KEY-PQ-1"));
    assert!(!id_text.contains("AGE-SECRET-KEY-1"));

    assert_pq_age(&ks.dir().join("search.age"));
    assert_eq!(get_key(&ks, "search"), KEY);
}

#[test]
fn legacy_x25519_keystore_loads_transparently_and_upgrades_to_pq() {
    let (_tmp, ks) = open_legacy_ks();

    assert!(!ks.is_post_quantum().unwrap());
    ks.set("search", &secret(KEY)).unwrap();
    ks.set("github", &secret(OTHER)).unwrap();

    // Before upgrade: files are X25519-encrypted and readable transparently.
    assert_legacy_age(&ks.dir().join("search.age"));
    assert_eq!(get_key(&ks, "search"), KEY);
    assert_eq!(get_key(&ks, "github"), OTHER);

    // Export works before upgrade.
    let (pre_bundle, count) = ks
        .export(&BackupTo::Passphrase(secret("before-pw")))
        .unwrap();
    assert_eq!(count, 2);

    // Upgrade to hybrid PQ.
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    let upgraded_id = std::fs::read_to_string(ks.dir().join("identity.txt")).unwrap();
    assert!(upgraded_id.contains("# public key: age1pq1"));
    assert!(upgraded_id.contains("AGE-SECRET-KEY-PQ-1"));
    assert!(!upgraded_id.contains(LEGACY_X25519_SK));
    assert_eq!(mode(&ks.dir().join("identity.txt")), 0o600);

    // Second upgrade call is an idempotent no-op and does not rotate the PQ identity.
    assert!(!ks.upgrade_to_post_quantum().unwrap());
    assert_eq!(
        std::fs::read_to_string(ks.dir().join("identity.txt")).unwrap(),
        upgraded_id
    );

    // Every `.age` file is now pure PQ and matches byte-for-byte on decrypt.
    for name in ["search", "github"] {
        let p = ks.dir().join(format!("{name}.age"));
        assert_pq_age(&p);
        assert_eq!(mode(&p), 0o600);
    }
    assert_eq!(get_key(&ks, "search"), KEY);
    assert_eq!(get_key(&ks, "github"), OTHER);

    // Old X25519-only identity can no longer decrypt the upgraded `.age` ciphertexts.
    let (_old_only, old_ks) = open_legacy_ks();
    std::fs::copy(ks.dir().join("search.age"), old_ks.dir().join("search.age")).unwrap();
    assert!(matches!(
        old_ks.get("search"),
        Err(KeystoreError::Undecryptable(_))
    ));

    // Pre-upgrade backup still restores cleanly onto the upgraded PQ hub.
    ks.remove("search").unwrap();
    let restored = ks
        .restore(&pre_bundle, &RestoreWith::Passphrase(secret("before-pw")))
        .unwrap();
    assert_eq!(restored, ["github", "search"]);
    assert_eq!(get_key(&ks, "search"), KEY);
    assert_pq_age(&ks.dir().join("search.age"));
}

#[test]
fn interrupted_upgrade_stays_readable_and_resumes_with_same_pq_key() {
    // Prepare a PQ identity from a scratch keystore to simulate Phase 1 already written.
    let (pq_id_text, _) = generate_pq_identity();
    let pq_secret_line = pq_id_text
        .lines()
        .find(|l| l.starts_with("AGE-SECRET-KEY-PQ-1"))
        .unwrap()
        .to_owned();

    // Start with a legacy keystore holding two keys: `old_one` and `already_pq`.
    let (_tmp, ks) = open_legacy_ks();
    ks.set("old_one", &secret(KEY)).unwrap();

    // Simulate a crash right after Phase 1 + re-encrypting `already_pq` (leaving `old_one`
    // encrypted under legacy X25519 and `identity.txt` holding both PQ and legacy).
    let transitional = format!("{pq_id_text}# legacy fallback\n{LEGACY_X25519_SK}\n");
    std::fs::write(ks.dir().join("identity.txt"), &transitional).unwrap();
    ks.set("already_pq", &secret(OTHER)).unwrap();

    // Mid-upgrade invariants:
    // 1. Not pure PQ yet.
    assert!(!ks.is_post_quantum().unwrap());
    // 2. Both legacy and PQ ciphertexts decrypt seamlessly.
    assert_legacy_age(&ks.dir().join("old_one.age"));
    assert_pq_age(&ks.dir().join("already_pq.age"));
    assert_eq!(get_key(&ks, "old_one"), KEY);
    assert_eq!(get_key(&ks, "already_pq"), OTHER);
    // 3. Export & restore work seamlessly mid-upgrade.
    let (mid_bundle, count) = ks
        .export(&BackupTo::Passphrase(secret("mid-upgrade")))
        .unwrap();
    assert_eq!(count, 2);
    ks.set("third", &secret(THIRD)).unwrap();
    assert_pq_age(&ks.dir().join("third.age"));

    // Resume upgrade: reuses the SAME PQ secret key, upgrades `old_one`, drops legacy.
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    let final_id = std::fs::read_to_string(ks.dir().join("identity.txt")).unwrap();
    assert!(final_id.contains(&pq_secret_line));
    assert!(!final_id.contains(LEGACY_X25519_SK));
    assert_eq!(get_key(&ks, "old_one"), KEY);
    assert_eq!(get_key(&ks, "already_pq"), OTHER);
    assert_eq!(get_key(&ks, "third"), THIRD);
    assert_pq_age(&ks.dir().join("old_one.age"));

    // Mid-upgrade backup restores cleanly after upgrade.
    let (_dest, dest_ks) = open_ks();
    dest_ks
        .restore(&mid_bundle, &RestoreWith::Passphrase(secret("mid-upgrade")))
        .unwrap();
    assert_eq!(get_key(&dest_ks, "old_one"), KEY);
    assert_eq!(get_key(&dest_ks, "already_pq"), OTHER);
}

#[test]
fn failed_upgrade_keeps_legacy_fallback_so_no_secrets_are_lost() {
    let (_tmp, ks) = open_legacy_ks();
    ks.set("good", &secret(KEY)).unwrap();
    // Place an undecryptable `.age` file that aborts Phase 2.
    std::fs::write(ks.dir().join("corrupt.age"), b"not valid age ciphertext").unwrap();

    assert!(matches!(
        ks.upgrade_to_post_quantum(),
        Err(KeystoreError::Undecryptable(ref n)) if n == "corrupt"
    ));
    // Legacy fallback is still present, so `good` is completely intact and readable.
    assert!(!ks.is_post_quantum().unwrap());
    assert_eq!(get_key(&ks, "good"), KEY);

    // Removing the bad file lets a retry complete cleanly.
    std::fs::remove_file(ks.dir().join("corrupt.age")).unwrap();
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    assert_eq!(get_key(&ks, "good"), KEY);
}

#[test]
fn backup_and_restore_support_both_pq_and_classical_x25519_recipients() {
    let (_src, from) = open_ks();
    from.set("search", &secret(KEY)).unwrap();
    from.set("github", &secret(OTHER)).unwrap();

    // (a) Hybrid PQ recipient (`age1pq1…`) + PQ identity (`AGE-SECRET-KEY-PQ-1…`).
    let (pq_id_text, pq_recipient) = generate_pq_identity();
    assert!(pq_recipient.starts_with("age1pq1"));

    let (pq_bundle, count) = from.export(&BackupTo::Recipient(pq_recipient)).unwrap();
    assert_eq!(count, 2);
    assert!(contains(&pq_bundle, b"-> mlkem768x25519 "));

    let (_dst_pq, to_pq) = open_ks();
    assert!(matches!(
        to_pq.restore(
            &pq_bundle,
            &RestoreWith::Identity(secret(&legacy_identity_file()))
        ),
        Err(KeystoreError::WrongBackupKey)
    ));
    let restored = to_pq
        .restore(&pq_bundle, &RestoreWith::Identity(secret(&pq_id_text)))
        .unwrap();
    assert_eq!(restored, ["github", "search"]);
    assert_eq!(get_key(&to_pq, "search"), KEY);
    assert_eq!(get_key(&to_pq, "github"), OTHER);

    // (b) Classical X25519 recipient (`age1…`) + X25519 identity (`AGE-SECRET-KEY-1…`).
    let (x25519_bundle, count) = from
        .export(&BackupTo::Recipient(LEGACY_X25519_PK.to_owned()))
        .unwrap();
    assert_eq!(count, 2);
    assert!(contains(&x25519_bundle, b"-> X25519 "));

    let (_dst_x, to_x) = open_ks();
    assert!(matches!(
        to_x.restore(&x25519_bundle, &RestoreWith::Identity(secret(&pq_id_text))),
        Err(KeystoreError::WrongBackupKey)
    ));
    let restored = to_x
        .restore(
            &x25519_bundle,
            &RestoreWith::Identity(secret(&legacy_identity_file())),
        )
        .unwrap();
    assert_eq!(restored, ["github", "search"]);
    assert_eq!(get_key(&to_x, "search"), KEY);
    assert_eq!(get_key(&to_x, "github"), OTHER);

    // (c) Combined multi-identity file opens both PQ and classical backups.
    let combined = format!("{pq_id_text}\n{}\n", legacy_identity_file());
    let (_dst_both, to_both) = open_ks();
    to_both
        .restore(&pq_bundle, &RestoreWith::Identity(secret(&combined)))
        .unwrap();
    to_both
        .restore(&x25519_bundle, &RestoreWith::Identity(secret(&combined)))
        .unwrap();
    assert_eq!(get_key(&to_both, "search"), KEY);

    // Bad recipient error mentions both formats.
    let err = from
        .export(&BackupTo::Recipient("not-a-recipient".into()))
        .unwrap_err();
    assert!(matches!(err, KeystoreError::BadRecipient));
    assert!(err.to_string().contains("age1pq1"));
}

#[test]
fn restore_identity_ignores_plugin_lines_while_hub_identity_stays_strict() {
    let (_src, from) = open_ks();
    from.set("search", &secret(KEY)).unwrap();

    let (pq_id, pq_recipient) = generate_pq_identity();
    let (bundle, _) = from.export(&BackupTo::Recipient(pq_recipient)).unwrap();

    // Owner's personal keys.txt containing a hardware plugin line alongside the PQ key.
    let personal_keys = format!(
        "# hardware key\nAGE-PLUGIN-YUBIKEY-1FAKEPLUGINENTRY0000000000000000000000\n{pq_id}"
    );
    let (_dst, to) = open_ks();
    to.restore(&bundle, &RestoreWith::Identity(secret(&personal_keys)))
        .unwrap();
    assert_eq!(get_key(&to, "search"), KEY);

    // By contrast, the hub's own identity.txt stays strict and fails closed on unknown lines.
    let (_corrupt, corrupt_ks) = open_ks();
    std::fs::write(corrupt_ks.dir().join("identity.txt"), &personal_keys).unwrap();
    assert!(matches!(
        corrupt_ks.is_post_quantum(),
        Err(KeystoreError::BadIdentity)
    ));
}

#[test]
fn upgrade_never_follows_symlinks_in_keystore_or_cookies_vault() {
    let (tmp, ks) = open_legacy_ks();
    let outside = tempfile::tempdir().unwrap();
    let victim_key = outside.path().join("victim.age");
    std::fs::write(&victim_key, b"untouched-outside-file").unwrap();
    let victim_vault_dir = outside.path().join("outside-vault");
    std::fs::create_dir_all(&victim_vault_dir).unwrap();
    let victim_vault_entry = victim_vault_dir.join("0123456789abcdef0123456789abcdef.age");
    std::fs::write(&victim_vault_entry, b"untouched-outside-vault").unwrap();

    ks.set("real", &secret(KEY)).unwrap();

    // Symlink a `.age` entry inside keystore and symlink `<state>/cookies` outside.
    std::os::unix::fs::symlink(&victim_key, ks.dir().join("linked.age")).unwrap();
    std::os::unix::fs::symlink(&victim_vault_dir, tmp.path().join("cookies")).unwrap();

    // `names()` skips symlinks, and `upgrade_to_post_quantum()` never follows them.
    assert_eq!(ks.names().unwrap(), ["real"]);
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    assert_eq!(get_key(&ks, "real"), KEY);
    assert_eq!(
        std::fs::read(&victim_key).unwrap(),
        b"untouched-outside-file"
    );
    assert_eq!(
        std::fs::read(&victim_vault_entry).unwrap(),
        b"untouched-outside-vault"
    );

    // Also test a real `<state>/cookies` directory whose `vault` child is a symlink.
    let (tmp2, ks2) = open_legacy_ks();
    ks2.set("real", &secret(KEY)).unwrap();
    std::fs::create_dir_all(tmp2.path().join("cookies")).unwrap();
    std::os::unix::fs::symlink(&victim_vault_dir, tmp2.path().join("cookies/vault")).unwrap();
    assert!(ks2.upgrade_to_post_quantum().unwrap());
    assert_eq!(
        std::fs::read(&victim_vault_entry).unwrap(),
        b"untouched-outside-vault"
    );
}

#[test]
fn concurrent_reads_writes_and_vault_puts_serialize_safely_across_pq_upgrade() {
    use std::sync::{Arc, Barrier};

    const ENTRY_A: &str = "0123456789abcdef0123456789abcdef";
    const ENTRY_B: &str = "fedcba9876543210fedcba9876543210";

    let (tmp, ks) = open_legacy_ks();
    ks.set("alpha", &secret("val-init")).unwrap();
    ks.set("beta", &secret("val-init")).unwrap();
    let vault = ks
        .vault(&tmp.path().join("cookies/vault"), 1 << 20)
        .unwrap();
    vault
        .put(ENTRY_A, &Secret::new(b"vault-init".to_vec()))
        .unwrap();

    let barrier = Arc::new(Barrier::new(5));

    // Thread 1: repeatedly updates keystore secrets.
    let ks1 = ks.clone();
    let b1 = Arc::clone(&barrier);
    let key_writer = std::thread::spawn(move || {
        b1.wait();
        for i in 0..40u32 {
            let val = format!("val-{i:02}");
            ks1.set("alpha", &secret(&val)).unwrap();
            ks1.set("gamma", &secret(&val)).unwrap();
        }
    });

    // Thread 2: repeatedly reads and exports keystore secrets.
    let ks2 = ks.clone();
    let b2 = Arc::clone(&barrier);
    let key_reader = std::thread::spawn(move || {
        b2.wait();
        for _ in 0..40 {
            let v = ks2.get("alpha").unwrap().expect("alpha must exist");
            assert!(v.expose().starts_with("val-"));
            let b = ks2.get("beta").unwrap().expect("beta must exist");
            assert_eq!(b.expose(), "val-init");
        }
    });

    // Thread 3: repeatedly writes and reads cookie vault entries.
    let v3 = vault.clone();
    let b3 = Arc::clone(&barrier);
    let vault_worker = std::thread::spawn(move || {
        b3.wait();
        for i in 0..40u32 {
            let payload = format!("vault-{i:02}").into_bytes();
            v3.put(ENTRY_B, &Secret::new(payload.clone())).unwrap();
            let got_a = v3.get(ENTRY_A).unwrap().expect("ENTRY_A must exist");
            assert_eq!(got_a.expose().as_slice(), b"vault-init");
            let got_b = v3.get(ENTRY_B).unwrap().expect("ENTRY_B must exist");
            assert_eq!(got_b.expose().as_slice(), payload.as_slice());
        }
    });

    // Threads 4 & 5: two concurrent callers attempt upgrade simultaneously.
    let ks4 = ks.clone();
    let v4 = vault.clone();
    let b4 = Arc::clone(&barrier);
    let upgrader1 = std::thread::spawn(move || {
        b4.wait();
        ks4.upgrade_to_post_quantum_with_vaults(&[&v4]).unwrap()
    });

    let ks5 = ks.clone();
    let v5 = vault.clone();
    let b5 = Arc::clone(&barrier);
    let upgrader2 = std::thread::spawn(move || {
        b5.wait();
        ks5.upgrade_to_post_quantum_with_vaults(&[&v5]).unwrap()
    });

    key_writer.join().unwrap();
    key_reader.join().unwrap();
    vault_worker.join().unwrap();
    let u1 = upgrader1.join().unwrap();
    let u2 = upgrader2.join().unwrap();
    // Exactly one upgrader performed the migration; the other observed pure PQ.
    assert_ne!(u1, u2);

    // Final state: pure PQ, zero lost writes, zero stranded legacy ciphertexts, private lock.
    assert!(ks.is_post_quantum().unwrap());
    assert_eq!(mode(&ks.dir().join(".lock")), 0o600);
    assert_eq!(get_key(&ks, "alpha"), "val-39");
    assert_eq!(get_key(&ks, "beta"), "val-init");
    assert_eq!(get_key(&ks, "gamma"), "val-39");
    assert_eq!(
        vault.get(ENTRY_A).unwrap().unwrap().expose().as_slice(),
        b"vault-init"
    );
    assert_eq!(
        vault.get(ENTRY_B).unwrap().unwrap().expose().as_slice(),
        b"vault-39"
    );
    for name in ["alpha", "beta", "gamma"] {
        assert_pq_age(&ks.dir().join(format!("{name}.age")));
    }
    for entry in [ENTRY_A, ENTRY_B] {
        assert_pq_age(&vault.dir().join(format!("{entry}.age")));
    }
}
