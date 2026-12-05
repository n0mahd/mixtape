//! The keystore against a real folder: round trips, what is on disk, permissions and
//! backups.

use std::os::unix::fs::PermissionsExt as _;
use std::path::Path;

use mixtape_keystore::{BackupTo, Keystore, KeystoreError, RestoreWith, Secret};

const KEY: &str = "test-key-not-real-0001";
const OTHER: &str = "test-key-not-real-0002";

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
