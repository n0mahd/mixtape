//! `mixtape-hub keystore …` as the owner runs it, in a throwaway home.

use std::io::Write as _;
use std::path::Path;
use std::process::{Command, Stdio};

const KEY: &str = "test-key-not-real-0001";

struct World {
    _tmp: tempfile::TempDir,
    root: std::path::PathBuf,
}

impl World {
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
        std::fs::write(
            root.join("hub.toml"),
            format!(
                "allowed_logins = [\"owner@example.com\"]\nknowledge = \"{}\"\nstate_dir = \"{}\"\n",
                root.join("knowledge").display(),
                state.display()
            ),
        )
        .unwrap();
        Self { _tmp: tmp, root }
    }

    fn state(&self) -> std::path::PathBuf {
        self.root.join("hubstate")
    }

    /// Runs `mixtape-hub keystore <args>` with `stdin` as its standard input.
    fn run(&self, args: &[&str], stdin: &str) -> (bool, String, String) {
        let r = &self.root;
        let mut child = Command::new(env!("CARGO_BIN_EXE_mixtape-hub"))
            .arg("keystore")
            .args(args)
            .env_clear()
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .env("HOME", r.join("home"))
            .env("XDG_CONFIG_HOME", r.join("config"))
            .env("XDG_STATE_HOME", r.join("state"))
            .env("XDG_DATA_HOME", r.join("data"))
            .env("XDG_CACHE_HOME", r.join("cache"))
            .env("XDG_RUNTIME_DIR", r.join("runtime"))
            .env("MIXTAPE_HUB_CONFIG", r.join("hub.toml"))
            .current_dir(r)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .unwrap();
        child
            .stdin
            .take()
            .unwrap()
            .write_all(stdin.as_bytes())
            .unwrap();
        let out = child.wait_with_output().unwrap();
        (
            out.status.success(),
            String::from_utf8_lossy(&out.stdout).into_owned(),
            String::from_utf8_lossy(&out.stderr).into_owned(),
        )
    }
}

fn no_key_in(dir: &Path) {
    for entry in walk(dir) {
        let bytes = std::fs::read(&entry).unwrap();
        assert!(
            !bytes.windows(KEY.len()).any(|w| w == KEY.as_bytes()),
            "{} holds the key",
            entry.display()
        );
    }
}

fn walk(dir: &Path) -> Vec<std::path::PathBuf> {
    let mut out = Vec::new();
    for e in std::fs::read_dir(dir).into_iter().flatten().flatten() {
        let p = e.path();
        if p.is_dir() {
            out.extend(walk(&p));
        } else {
            out.push(p);
        }
    }
    out
}

#[test]
fn set_list_export_and_restore_on_a_new_hub() {
    let old = World::new();
    let (ok, out, err) = old.run(&["set", "search"], &format!("{KEY}\n"));
    assert!(ok, "{err}");
    assert!(out.contains("Stored search"));
    assert!(!out.contains(KEY) && !err.contains(KEY));
    let (ok, out, _) = old.run(&["list"], "");
    assert!(ok);
    assert_eq!(out, "search\n");
    no_key_in(&old.state());

    let backup = old.root.join("backup.age");
    let backup_s = backup.to_str().unwrap();
    let (ok, out, err) = old.run(&["export", backup_s], "pass phrase for tests\n");
    assert!(ok, "{err}");
    assert!(out.contains("Wrote 1 key"));
    no_key_in(&old.root);
    // An existing file is never overwritten.
    let (ok, _, err) = old.run(&["export", backup_s], "pass phrase for tests\n");
    assert!(!ok && err.contains("must not exist yet"));

    let new = World::new();
    let (ok, _, err) = new.run(&["restore", backup_s], "wrong\n");
    assert!(!ok && err.contains("couldn't be decrypted"), "{err}");
    let (ok, out, err) = new.run(&["restore", backup_s], "pass phrase for tests\n");
    assert!(ok, "{err}");
    assert_eq!(out, "Restored 1 key: search\n");
    let got = mixtape_keystore::Keystore::open(&new.state())
        .unwrap()
        .get("search")
        .unwrap()
        .unwrap();
    assert_eq!(got.expose(), KEY);

    let (ok, out, _) = new.run(&["remove", "search"], "");
    assert!(ok && out.contains("Removed search"));
    let (ok, out, _) = new.run(&["list"], "");
    assert!(ok && out.is_empty());
}
