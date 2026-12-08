//! The keystore against a real folder: round trips, what is on disk, permissions and
//! backups.

use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;

use mixtape_keystore::{BackupTo, Keystore, KeystoreError, RestoreWith, Secret};

const KEY: &str = "test-key-not-real-0001";
const OTHER: &str = "test-key-not-real-0002";
const THIRD: &str = "test-key-not-real-0003";

// Standard `age` test vector X25519 keypair (never used in production).
const LEGACY_X25519_SK: &str =
    "AGE-SECRET-KEY-1GQ9778VQXMMJVE8SK7J6VT8UJ4HDQAJUVSFCWCM02D8GEWQ72PVQ2Y5J33";
const LEGACY_X25519_PK: &str = "age1t7rxyev2z3rw82stdlrrepyc39nvn86l5078zqkf5uasdy86jp6svpy7pa";

fn legacy_identity_file() -> String {
    format!("# legacy test identity\n# public key: {LEGACY_X25519_PK}\n{LEGACY_X25519_SK}\n")
}

fn write_legacy_identity(ks: &Keystore) {
    let path = ks.dir().join("identity.txt");
    std::fs::write(&path, legacy_identity_file()).unwrap();
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
}

fn secret(s: &str) -> Secret<String> {
    Secret::new(s.to_owned())
}

fn mode(p: &Path) -> u32 {
    std::fs::metadata(p).unwrap().permissions().mode() & 0o777
}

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

fn contains(hay: &[u8], needle: &str) -> bool {
    hay.windows(needle.len()).any(|w| w == needle.as_bytes())
}

#[test]
fn a_key_round_trips_and_can_be_replaced_and_removed() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    assert!(ks.get("search").unwrap().is_none());
    ks.set("search", &secret(KEY)).unwrap();
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), KEY);
    ks.set("search", &secret(OTHER)).unwrap();
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), OTHER);
    ks.set("github.token", &secret(KEY)).unwrap();
    assert_eq!(ks.names().unwrap(), ["github.token", "search"]);
    assert!(ks.has("search"));
    assert!(ks.remove("search").unwrap());
    assert!(!ks.remove("search").unwrap());
    assert_eq!(ks.names().unwrap(), ["github.token"]);

    // A second handle (the CLI while the hub runs) reads the same keys.
    let again = Keystore::open(tmp.path()).unwrap();
    assert_eq!(again.get("github.token").unwrap().unwrap().expose(), KEY);
}

#[test]
fn files_on_disk_never_hold_the_plaintext() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    ks.set("search", &secret(KEY)).unwrap();
    for (path, bytes) in all_bytes(ks.dir()) {
        assert!(!contains(&bytes, KEY), "{path} holds the key in plain text");
    }
    let file = std::fs::read(ks.dir().join("search.age")).unwrap();
    assert!(file.starts_with(b"age-encryption.org/v1\n"));
}

#[test]
fn the_folder_and_every_file_are_private() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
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
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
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
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    let e = ks.set("ok", &secret(&format!("{KEY}\n"))).unwrap_err();
    assert!(!e.to_string().contains(KEY));
    assert!(!format!("{e:?}").contains(KEY));
}

#[test]
fn a_passphrase_backup_restores_on_another_hub() {
    let a = tempfile::tempdir().unwrap();
    let b = tempfile::tempdir().unwrap();
    let from = Keystore::open(a.path()).unwrap();
    from.set("search", &secret(KEY)).unwrap();
    from.set("github", &secret(OTHER)).unwrap();
    let (bundle, count) = from
        .export(&BackupTo::Passphrase(secret("correct horse battery")))
        .unwrap();
    assert_eq!(count, 2);
    assert!(!contains(&bundle, KEY) && !contains(&bundle, OTHER));

    let to = Keystore::open(b.path()).unwrap();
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
    assert_eq!(to.get("search").unwrap().unwrap().expose(), KEY);
    assert_eq!(to.get("github").unwrap().unwrap().expose(), OTHER);
    // The new hub has its own identity: the restored files aren't copies of the old ones.
    assert_ne!(
        std::fs::read(from.dir().join("identity.txt")).unwrap(),
        std::fs::read(to.dir().join("identity.txt")).unwrap()
    );
}

#[test]
fn a_recipient_backup_opens_only_with_that_identity() {
    let a = tempfile::tempdir().unwrap();
    let from = Keystore::open(a.path()).unwrap();
    from.set("search", &secret(KEY)).unwrap();

    // The owner's own age identity, kept offline.
    let owner = tempfile::tempdir().unwrap();
    let offline = Keystore::open(owner.path()).unwrap();
    offline.set("x", &secret(OTHER)).unwrap();
    let identity_text = std::fs::read_to_string(offline.dir().join("identity.txt")).unwrap();
    let recipient = identity_text
        .lines()
        .find_map(|l| l.strip_prefix("# public key: "))
        .unwrap()
        .to_owned();

    assert!(matches!(
        from.export(&BackupTo::Recipient("age1notarecipient".into())),
        Err(KeystoreError::BadRecipient)
    ));
    let (bundle, _) = from.export(&BackupTo::Recipient(recipient)).unwrap();

    let b = tempfile::tempdir().unwrap();
    let to = Keystore::open(b.path()).unwrap();
    // This hub's own identity doesn't open it.
    let wrong = std::fs::read_to_string(from.dir().join("identity.txt")).unwrap();
    assert!(
        to.restore(&bundle, &RestoreWith::Identity(secret(&wrong)))
            .is_err()
    );
    to.restore(&bundle, &RestoreWith::Identity(secret(&identity_text)))
        .unwrap();
    assert_eq!(to.get("search").unwrap().unwrap().expose(), KEY);
}

#[test]
fn an_empty_keystore_exports_and_a_stranger_file_is_refused() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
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
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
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

    let ct = std::fs::read(ks.dir().join("search.age")).unwrap();
    assert!(contains(&ct, "-> mlkem768x25519 "));
    assert!(!contains(&ct, "-> X25519 "));
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), KEY);
}

#[test]
fn legacy_x25519_keystore_loads_transparently_and_upgrades_to_pq() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    write_legacy_identity(&ks);

    assert!(!ks.is_post_quantum().unwrap());
    ks.set("search", &secret(KEY)).unwrap();
    ks.set("github", &secret(OTHER)).unwrap();

    // Before upgrade: files are X25519-encrypted and readable transparently.
    let search_before = std::fs::read(ks.dir().join("search.age")).unwrap();
    assert!(contains(&search_before, "-> X25519 "));
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), KEY);
    assert_eq!(ks.get("github").unwrap().unwrap().expose(), OTHER);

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
        let ct = std::fs::read(ks.dir().join(format!("{name}.age"))).unwrap();
        assert!(contains(&ct, "-> mlkem768x25519 "));
        assert!(!contains(&ct, "-> X25519 "));
        assert_eq!(mode(&ks.dir().join(format!("{name}.age"))), 0o600);
    }
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), KEY);
    assert_eq!(ks.get("github").unwrap().unwrap().expose(), OTHER);

    // Old X25519-only identity can no longer decrypt the upgraded `.age` ciphertexts.
    let old_only = tempfile::tempdir().unwrap();
    let old_ks = Keystore::open(old_only.path()).unwrap();
    write_legacy_identity(&old_ks);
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
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), KEY);
    let restored_ct = std::fs::read(ks.dir().join("search.age")).unwrap();
    assert!(contains(&restored_ct, "-> mlkem768x25519 "));
}

#[test]
fn interrupted_upgrade_stays_readable_and_resumes_with_same_pq_key() {
    // Prepare a PQ identity from a scratch keystore to simulate Phase 1 already written.
    let scratch = tempfile::tempdir().unwrap();
    let pq_source = Keystore::open(scratch.path()).unwrap();
    pq_source.set("seed", &secret(KEY)).unwrap();
    let pq_id_text = std::fs::read_to_string(pq_source.dir().join("identity.txt")).unwrap();
    let pq_secret_line = pq_id_text
        .lines()
        .find(|l| l.starts_with("AGE-SECRET-KEY-PQ-1"))
        .unwrap()
        .to_owned();

    // Start with a legacy keystore holding two keys: `old_one` and `already_pq`.
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    write_legacy_identity(&ks);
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
    assert!(contains(
        &std::fs::read(ks.dir().join("old_one.age")).unwrap(),
        "-> X25519 "
    ));
    assert!(contains(
        &std::fs::read(ks.dir().join("already_pq.age")).unwrap(),
        "-> mlkem768x25519 "
    ));
    assert_eq!(ks.get("old_one").unwrap().unwrap().expose(), KEY);
    assert_eq!(ks.get("already_pq").unwrap().unwrap().expose(), OTHER);
    // 3. Export & restore work seamlessly mid-upgrade.
    let (mid_bundle, count) = ks
        .export(&BackupTo::Passphrase(secret("mid-upgrade")))
        .unwrap();
    assert_eq!(count, 2);
    ks.set("third", &secret(THIRD)).unwrap();
    assert!(contains(
        &std::fs::read(ks.dir().join("third.age")).unwrap(),
        "-> mlkem768x25519 "
    ));

    // Resume upgrade: reuses the SAME PQ secret key, upgrades `old_one`, drops legacy.
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    let final_id = std::fs::read_to_string(ks.dir().join("identity.txt")).unwrap();
    assert!(final_id.contains(&pq_secret_line));
    assert!(!final_id.contains(LEGACY_X25519_SK));
    assert_eq!(ks.get("old_one").unwrap().unwrap().expose(), KEY);
    assert_eq!(ks.get("already_pq").unwrap().unwrap().expose(), OTHER);
    assert_eq!(ks.get("third").unwrap().unwrap().expose(), THIRD);
    assert!(contains(
        &std::fs::read(ks.dir().join("old_one.age")).unwrap(),
        "-> mlkem768x25519 "
    ));

    // Mid-upgrade backup restores cleanly after upgrade.
    let dest = tempfile::tempdir().unwrap();
    let dest_ks = Keystore::open(dest.path()).unwrap();
    dest_ks
        .restore(&mid_bundle, &RestoreWith::Passphrase(secret("mid-upgrade")))
        .unwrap();
    assert_eq!(dest_ks.get("old_one").unwrap().unwrap().expose(), KEY);
    assert_eq!(dest_ks.get("already_pq").unwrap().unwrap().expose(), OTHER);
}

#[test]
fn failed_upgrade_keeps_legacy_fallback_so_no_secrets_are_lost() {
    let tmp = tempfile::tempdir().unwrap();
    let ks = Keystore::open(tmp.path()).unwrap();
    write_legacy_identity(&ks);
    ks.set("good", &secret(KEY)).unwrap();
    // Place an undecryptable `.age` file that aborts Phase 2.
    std::fs::write(ks.dir().join("corrupt.age"), b"not valid age ciphertext").unwrap();

    assert!(matches!(
        ks.upgrade_to_post_quantum(),
        Err(KeystoreError::Undecryptable(ref n)) if n == "corrupt"
    ));
    // Legacy fallback is still present, so `good` is completely intact and readable.
    assert!(!ks.is_post_quantum().unwrap());
    assert_eq!(ks.get("good").unwrap().unwrap().expose(), KEY);

    // Removing the bad file lets a retry complete cleanly.
    std::fs::remove_file(ks.dir().join("corrupt.age")).unwrap();
    assert!(ks.upgrade_to_post_quantum().unwrap());
    assert!(ks.is_post_quantum().unwrap());
    assert_eq!(ks.get("good").unwrap().unwrap().expose(), KEY);
}

#[test]
fn backup_and_restore_support_both_pq_and_classical_x25519_recipients() {
    let src = tempfile::tempdir().unwrap();
    let from = Keystore::open(src.path()).unwrap();
    from.set("search", &secret(KEY)).unwrap();
    from.set("github", &secret(OTHER)).unwrap();

    // (a) Hybrid PQ recipient (`age1pq1…`) + PQ identity (`AGE-SECRET-KEY-PQ-1…`).
    let pq_owner = tempfile::tempdir().unwrap();
    let pq_offline = Keystore::open(pq_owner.path()).unwrap();
    pq_offline.set("init", &secret(KEY)).unwrap();
    let pq_id_text = std::fs::read_to_string(pq_offline.dir().join("identity.txt")).unwrap();
    let pq_recipient = pq_id_text
        .lines()
        .find_map(|l| l.strip_prefix("# public key: "))
        .unwrap()
        .to_owned();
    assert!(pq_recipient.starts_with("age1pq1"));

    let (pq_bundle, count) = from.export(&BackupTo::Recipient(pq_recipient)).unwrap();
    assert_eq!(count, 2);
    assert!(contains(&pq_bundle, "-> mlkem768x25519 "));

    let dst_pq = tempfile::tempdir().unwrap();
    let to_pq = Keystore::open(dst_pq.path()).unwrap();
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
    assert_eq!(to_pq.get("search").unwrap().unwrap().expose(), KEY);
    assert_eq!(to_pq.get("github").unwrap().unwrap().expose(), OTHER);

    // (b) Classical X25519 recipient (`age1…`) + X25519 identity (`AGE-SECRET-KEY-1…`).
    let (x25519_bundle, count) = from
        .export(&BackupTo::Recipient(LEGACY_X25519_PK.to_owned()))
        .unwrap();
    assert_eq!(count, 2);
    assert!(contains(&x25519_bundle, "-> X25519 "));

    let dst_x = tempfile::tempdir().unwrap();
    let to_x = Keystore::open(dst_x.path()).unwrap();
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
    assert_eq!(to_x.get("search").unwrap().unwrap().expose(), KEY);
    assert_eq!(to_x.get("github").unwrap().unwrap().expose(), OTHER);

    // (c) Combined multi-identity file opens both PQ and classical backups.
    let combined = format!("{pq_id_text}\n{}\n", legacy_identity_file());
    let dst_both = tempfile::tempdir().unwrap();
    let to_both = Keystore::open(dst_both.path()).unwrap();
    to_both
        .restore(&pq_bundle, &RestoreWith::Identity(secret(&combined)))
        .unwrap();
    to_both
        .restore(&x25519_bundle, &RestoreWith::Identity(secret(&combined)))
        .unwrap();
    assert_eq!(to_both.get("search").unwrap().unwrap().expose(), KEY);

    // Bad recipient error mentions both formats.
    let err = from
        .export(&BackupTo::Recipient("not-a-recipient".into()))
        .unwrap_err();
    assert!(matches!(err, KeystoreError::BadRecipient));
    assert!(err.to_string().contains("age1pq1"));
}
