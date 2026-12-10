//! End-to-end integration tests for automatic post-quantum keystore upgrade on hub startup.

use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
use std::os::unix::net::UnixStream;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant, SystemTime};

use mixtape_hub::upgrade_keystore_on_startup;
use mixtape_keystore::{Keystore, Secret};

/// Fixed legacy X25519 age test identity (non-production test fixture).
const LEGACY_X25519_SK: &str =
    "AGE-SECRET-KEY-1GQ9778VQXMMJVE8SK7J6VT8UJ4HDQAJUVSFCWCM02D8GEWQ72PVQ2Y5J33";
const LEGACY_X25519_PK: &str = "age1t7rxyev2z3rw82stdlrrepyc39nvn86l5078zqkf5uasdy86jp6svpy7pa";

const SECRET_SEARCH: &str = "test-search-secret-not-real-0001";
const SECRET_GITHUB: &str = "test-github-secret-not-real-0002";
const COOKIE_HASH_A: &str = "0123456789abcdef0123456789abcdef";
const COOKIE_HASH_B: &str = "fedcba9876543210fedcba9876543210";
const COOKIE_BLOB_A: &[u8] = b"canary-cookie-session-value-alpha-0001";
const COOKIE_BLOB_B: &[u8] = b"canary-cookie-session-value-beta-\x00\xff-0002";

struct HubFixture {
    _tmp: tempfile::TempDir,
    root: PathBuf,
}

impl HubFixture {
    fn new() -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().to_path_buf();
        for d in [
            "home",
            "config",
            "state",
            "data",
            "cache",
            "runtime",
            "knowledge",
        ] {
            std::fs::create_dir_all(root.join(d)).unwrap();
        }
        let state = root.join("hubstate");
        let sock = root.join("hub.sock");
        std::fs::write(
            root.join("hub.toml"),
            format!(
                "auth = \"passkey\"\npublic_url = \"http://localhost:7443\"\nsocket = \"{}\"\nknowledge = \"{}\"\nstate_dir = \"{}\"\n",
                sock.display(),
                root.join("knowledge").display(),
                state.display(),
            ),
        )
        .unwrap();
        Self { _tmp: tmp, root }
    }

    fn state(&self) -> PathBuf {
        self.root.join("hubstate")
    }

    fn socket(&self) -> PathBuf {
        self.root.join("hub.sock")
    }

    fn cookie_vault_dir(&self) -> PathBuf {
        self.state().join("cookies/vault")
    }

    fn seed_legacy_identity(&self) -> Keystore {
        let ks = Keystore::open(&self.state()).unwrap();
        let id_path = ks.dir().join("identity.txt");
        std::fs::write(
            &id_path,
            format!("# public key: {LEGACY_X25519_PK}\n{LEGACY_X25519_SK}\n"),
        )
        .unwrap();
        std::fs::set_permissions(&id_path, std::fs::Permissions::from_mode(0o600)).unwrap();
        ks
    }

    fn hub_command(&self) -> Command {
        let r = &self.root;
        let mut cmd = Command::new(env!("CARGO_BIN_EXE_mixtape-hub"));
        cmd.arg("serve")
            .env_clear()
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .env("HOME", r.join("home"))
            .env("XDG_CONFIG_HOME", r.join("config"))
            .env("XDG_STATE_HOME", r.join("state"))
            .env("XDG_DATA_HOME", r.join("data"))
            .env("XDG_CACHE_HOME", r.join("cache"))
            .env("XDG_RUNTIME_DIR", r.join("runtime"))
            .env("MIXTAPE_HUB_CONFIG", r.join("hub.toml"))
            .env("RUST_LOG", "info")
            .current_dir(r)
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        cmd
    }

    /// Starts the real `mixtape-hub` binary, waits until its Unix socket accepts
    /// connections, sends SIGTERM for a clean shutdown, and returns `(stdout, stderr)`.
    fn run_hub_until_ready(&self) -> (String, String) {
        let sock = self.socket();
        let _ = std::fs::remove_file(&sock);

        let mut child = self.hub_command().spawn().unwrap();
        let deadline = Instant::now() + Duration::from_secs(15);
        loop {
            if UnixStream::connect(&sock).is_ok() {
                break;
            }
            if let Some(status) = child.try_wait().unwrap() {
                let out = child.wait_with_output().unwrap();
                panic!(
                    "mixtape-hub exited prematurely ({status}):\nstdout:\n{}\nstderr:\n{}",
                    String::from_utf8_lossy(&out.stdout),
                    String::from_utf8_lossy(&out.stderr)
                );
            }
            assert!(
                Instant::now() < deadline,
                "timed out waiting for mixtape-hub to listen on {}",
                sock.display()
            );
            std::thread::sleep(Duration::from_millis(25));
        }

        let _ = Command::new("kill")
            .args(["-TERM", &child.id().to_string()])
            .status();
        let out = child.wait_with_output().unwrap();
        (
            String::from_utf8_lossy(&out.stdout).into_owned(),
            String::from_utf8_lossy(&out.stderr).into_owned(),
        )
    }
}

fn contains(haystack: &[u8], needle: &[u8]) -> bool {
    haystack.windows(needle.len()).any(|w| w == needle)
}

fn mode(path: &Path) -> u32 {
    std::fs::metadata(path).unwrap().permissions().mode() & 0o777
}

fn file_stamp(path: &Path) -> (Vec<u8>, u64, SystemTime) {
    let bytes = std::fs::read(path).unwrap();
    let meta = std::fs::metadata(path).unwrap();
    (bytes, meta.ino(), meta.modified().unwrap())
}

fn assert_no_secrets_in_logs(stderr: &str) {
    assert!(!stderr.contains(SECRET_SEARCH), "secret leaked in logs");
    assert!(!stderr.contains(SECRET_GITHUB), "secret leaked in logs");
    assert!(
        !stderr.contains("canary-cookie-session-value"),
        "cookie value leaked in logs"
    );
    assert!(
        !stderr.contains("AGE-SECRET-KEY"),
        "age secret key leaked in logs"
    );
}

#[test]
fn hub_startup_upgrades_legacy_x25519_keystore_and_cookie_vault_end_to_end() {
    let hub = HubFixture::new();
    let ks = hub.seed_legacy_identity();
    assert!(!ks.is_post_quantum().unwrap());

    // Populate legacy X25519 secrets and cookie vault entries.
    ks.set("search", &Secret::new(SECRET_SEARCH.to_owned()))
        .unwrap();
    ks.set("github", &Secret::new(SECRET_GITHUB.to_owned()))
        .unwrap();
    let cookie_dir = hub.cookie_vault_dir();
    let vault = ks.vault(&cookie_dir, 1 << 20).unwrap();
    vault
        .put(COOKIE_HASH_A, &Secret::new(COOKIE_BLOB_A.to_vec()))
        .unwrap();
    vault
        .put(COOKIE_HASH_B, &Secret::new(COOKIE_BLOB_B.to_vec()))
        .unwrap();

    // Confirm legacy X25519 ciphertexts before hub startup.
    assert!(contains(
        &std::fs::read(ks.dir().join("search.age")).unwrap(),
        b"-> X25519 "
    ));
    assert!(contains(
        &std::fs::read(cookie_dir.join(format!("{COOKIE_HASH_A}.age"))).unwrap(),
        b"-> X25519 "
    ));

    // 1. First startup upgrades the legacy keystore and cookie vault automatically.
    let (stdout, stderr) = hub.run_hub_until_ready();
    let logs = format!("{stdout}\n{stderr}");
    assert!(
        logs.contains("upgraded hub keystore to hybrid post-quantum (ML-KEM-768 + X25519)"),
        "expected PQ upgrade info log in hub output, got:\n{logs}"
    );
    assert_no_secrets_in_logs(&logs);

    assert!(ks.is_post_quantum().unwrap());
    let id_path = ks.dir().join("identity.txt");
    let id_text = std::fs::read_to_string(&id_path).unwrap();
    assert!(id_text.contains("# public key: age1pq1"));
    assert!(id_text.contains("AGE-SECRET-KEY-PQ-1"));
    assert!(!id_text.contains(LEGACY_X25519_SK));
    assert_eq!(mode(&id_path), 0o600);

    // Every secret and cookie vault entry is now hybrid PQ and decrypts identically.
    for name in ["search", "github"] {
        let p = ks.dir().join(format!("{name}.age"));
        let ct = std::fs::read(&p).unwrap();
        assert!(contains(&ct, b"-> mlkem768x25519 "));
        assert!(!contains(&ct, b"-> X25519 "));
        assert_eq!(mode(&p), 0o600);
    }
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), SECRET_SEARCH);
    assert_eq!(ks.get("github").unwrap().unwrap().expose(), SECRET_GITHUB);

    for (hash, expected) in [
        (COOKIE_HASH_A, COOKIE_BLOB_A),
        (COOKIE_HASH_B, COOKIE_BLOB_B),
    ] {
        let p = cookie_dir.join(format!("{hash}.age"));
        let ct = std::fs::read(&p).unwrap();
        assert!(contains(&ct, b"-> mlkem768x25519 "));
        assert!(!contains(&ct, b"-> X25519 "));
        assert_eq!(mode(&p), 0o600);
        assert!(!contains(&ct, expected));
        assert_eq!(
            vault.get(hash).unwrap().unwrap().expose().as_slice(),
            expected
        );
    }

    // 2. Second startup on the already-PQ keystore is an idempotent no-op with zero writes.
    let id_before = file_stamp(&id_path);
    let search_before = file_stamp(&ks.dir().join("search.age"));
    let cookie_before = file_stamp(&cookie_dir.join(format!("{COOKIE_HASH_A}.age")));

    let (stdout_again, stderr_again) = hub.run_hub_until_ready();
    let logs_again = format!("{stdout_again}\n{stderr_again}");
    assert!(
        !logs_again.contains("upgraded hub keystore"),
        "already-PQ startup must not re-run upgrade, got:\n{logs_again}"
    );
    assert_no_secrets_in_logs(&logs_again);

    assert_eq!(
        file_stamp(&id_path),
        id_before,
        "identity.txt must not change"
    );
    assert_eq!(
        file_stamp(&ks.dir().join("search.age")),
        search_before,
        "keystore secret file must not be rewritten"
    );
    assert_eq!(
        file_stamp(&cookie_dir.join(format!("{COOKIE_HASH_A}.age"))),
        cookie_before,
        "cookie vault file must not be rewritten"
    );
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), SECRET_SEARCH);
    assert_eq!(
        vault
            .get(COOKIE_HASH_A)
            .unwrap()
            .unwrap()
            .expose()
            .as_slice(),
        COOKIE_BLOB_A
    );
}

#[test]
fn upgrade_keystore_on_startup_is_noop_on_fresh_and_already_pq_keystores() {
    let tmp = tempfile::tempdir().unwrap();
    let state = tmp.path();

    // Fresh state dir with no identity.txt yet: true zero-write no-op (no keystore/, .lock, or cookies/).
    assert!(!upgrade_keystore_on_startup(state).unwrap());
    assert!(!state.join("keystore").exists());
    assert!(!state.join("keystore/.lock").exists());
    assert!(!state.join("keystore/identity.txt").exists());
    assert!(!state.join("cookies").exists());

    // After first use (hybrid PQ identity created lazily), startup upgrade is a zero-write no-op.
    let ks = Keystore::open(state).unwrap();
    ks.set("search", &Secret::new(SECRET_SEARCH.to_owned()))
        .unwrap();
    assert!(ks.is_post_quantum().unwrap());

    let id_path = ks.dir().join("identity.txt");
    let key_path = ks.dir().join("search.age");
    let id_before = file_stamp(&id_path);
    let key_before = file_stamp(&key_path);

    assert!(!upgrade_keystore_on_startup(state).unwrap());
    assert_eq!(file_stamp(&id_path), id_before);
    assert_eq!(file_stamp(&key_path), key_before);
    assert!(!state.join("cookies").exists());
}

#[test]
fn hub_startup_fails_closed_on_upgrade_error_without_losing_secrets_and_resumes_cleanly() {
    let hub = HubFixture::new();
    let ks = hub.seed_legacy_identity();
    ks.set("search", &Secret::new(SECRET_SEARCH.to_owned()))
        .unwrap();
    let cookie_dir = hub.cookie_vault_dir();
    let vault = ks.vault(&cookie_dir, 1 << 20).unwrap();
    vault
        .put(COOKIE_HASH_A, &Secret::new(COOKIE_BLOB_A.to_vec()))
        .unwrap();

    // Plant an undecryptable `.age` file to force Phase 2 failure.
    let corrupt_path = ks.dir().join("broken.age");
    std::fs::write(&corrupt_path, b"not a valid age file").unwrap();

    let out = hub.hub_command().output().unwrap();
    assert!(
        !out.status.success(),
        "hub startup must fail closed when keystore upgrade fails"
    );
    let stdout = String::from_utf8_lossy(&out.stdout);
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("can't upgrade keystore to post-quantum"),
        "expected clear startup failure message, got:\n{stderr}"
    );
    assert_no_secrets_in_logs(&format!("{stdout}\n{stderr}"));

    // Legacy fallback was preserved: all existing secrets & cookies stay readable.
    assert!(!ks.is_post_quantum().unwrap());
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), SECRET_SEARCH);
    assert_eq!(
        vault
            .get(COOKIE_HASH_A)
            .unwrap()
            .unwrap()
            .expose()
            .as_slice(),
        COOKIE_BLOB_A
    );

    // Once the broken file is removed, restarting resumes the upgrade cleanly to pure PQ.
    std::fs::remove_file(&corrupt_path).unwrap();
    let (stdout_ok, stderr_ok) = hub.run_hub_until_ready();
    let logs_ok = format!("{stdout_ok}\n{stderr_ok}");
    assert!(
        logs_ok.contains("upgraded hub keystore to hybrid post-quantum (ML-KEM-768 + X25519)"),
        "expected resumed upgrade info log, got:\n{logs_ok}"
    );
    assert_no_secrets_in_logs(&logs_ok);
    assert!(ks.is_post_quantum().unwrap());
    assert_eq!(ks.get("search").unwrap().unwrap().expose(), SECRET_SEARCH);
    assert_eq!(
        vault
            .get(COOKIE_HASH_A)
            .unwrap()
            .unwrap()
            .expose()
            .as_slice(),
        COOKIE_BLOB_A
    );
}
