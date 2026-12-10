//! Shared fixture, golden-file and format-output helpers for `mixtape-harness` tests.

#![allow(dead_code, reason = "each suite module uses a subset of helpers")]

use std::fs;
use std::path::PathBuf;

use mixtape_harness::Change;

pub fn fixture(path: &str) -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures")
        .join(path)
}

pub fn read(path: &str) -> Vec<u8> {
    fs::read(fixture(path)).unwrap_or_else(|e| panic!("{path}: {e}"))
}

pub fn read_string(path: &str) -> String {
    fs::read_to_string(fixture(path)).unwrap_or_else(|e| panic!("{path}: {e}"))
}

pub fn assert_golden(path: &str, got: &[u8]) {
    let full = fixture(path);
    if std::env::var_os("BLESS").is_some() {
        fs::write(&full, got).unwrap();
    }
    let want = fs::read(&full).unwrap_or_else(|e| panic!("{}: {e}", full.display()));
    assert_eq!(
        String::from_utf8_lossy(got),
        String::from_utf8_lossy(&want),
        "{path} differs; rerun with BLESS=1 and review"
    );
}

pub fn written(change: Change) -> Vec<u8> {
    match change {
        Change::Write(bytes) => bytes,
        other => panic!("expected a write, got {other:?}"),
    }
}

pub fn text(bytes: &[u8]) -> &str {
    std::str::from_utf8(bytes).unwrap()
}

pub fn p(s: &str) -> PathBuf {
    PathBuf::from(s)
}
