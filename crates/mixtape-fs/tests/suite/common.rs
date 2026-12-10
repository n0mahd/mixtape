//! Shared file and fixture helpers for `mixtape-fs` integration tests.

#![allow(dead_code, reason = "each suite module uses a subset of helpers")]

use std::fs;
use std::path::Path;

pub fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

pub fn write_skill(dir: &Path, body: &str) {
    write(
        &dir.join("SKILL.md"),
        &format!("---\ndescription: x\n---\n{body}\n"),
    );
}
