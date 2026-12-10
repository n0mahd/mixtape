//! T3 Code user themes (`~/.t3/userdata/themes/<slug>.json`) and optional keybindings
//! (`~/.t3/userdata/keybindings.json`), planned only when `~/.t3` exists on this machine.
//!
//! T3 Code's `EnvironmentThemeService` opens `~/.t3/userdata/themes/*.json` with `O_NOFOLLOW`
//! and ignores symlinks, so Mixtape writes managed **regular files** atomically and tracks
//! their SHA-256 digests in [`T3_THEMES_RECORD`]. Legacy Mixtape symlinks pointing into
//! `managed` roots are atomically replaced with regular files; unrelated user-owned files
//! and foreign symlinks are never overwritten during passive sync.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use sha2::{Digest as _, Sha256};

use crate::desired::Desired;
use crate::display;
use crate::fsx;

use super::{Action, MAX_FILE, Plan, normalize, same_file};

/// mxtp's record of the regular T3 Code theme files it wrote, under the home:
/// filename (`"mixtape.json"`) → lowercase SHA-256 hex digest of the bytes Mixtape wrote.
pub const T3_THEMES_RECORD: &str = ".local/state/mixtape-client/t3-themes.json";

/// Lowercase SHA-256 hex digest of `bytes`.
#[must_use]
pub fn sha256_hex(bytes: &[u8]) -> String {
    let digest = Sha256::digest(bytes);
    digest.iter().fold(String::with_capacity(64), |mut out, b| {
        let _ = write!(out, "{b:02x}");
        out
    })
}

/// Reads Mixtape's T3 theme digest record (`~/.local/state/mixtape-client/t3-themes.json`).
/// Missing, unreadable, symlinked, or malformed records are treated as empty.
#[must_use]
pub fn read_themes_record(home: &Path) -> (Option<Vec<u8>>, BTreeMap<String, String>) {
    let path = home.join(T3_THEMES_RECORD);
    let bytes = match fs::symlink_metadata(&path) {
        Ok(m) if m.is_file() && m.len() <= MAX_FILE => fs::read(&path).ok(),
        _ => None,
    };
    let map = bytes
        .as_deref()
        .and_then(|b| serde_json::from_slice::<BTreeMap<String, String>>(b).ok())
        .unwrap_or_default();
    (bytes, map)
}

/// Atomically writes (or removes when empty) `~/.local/state/mixtape-client/t3-themes.json`,
/// refusing symlinks.
///
/// # Errors
/// If the record path is a symlink/non-regular file or cannot be written/removed.
pub fn write_themes_record(home: &Path, record: &BTreeMap<String, String>) -> io::Result<()> {
    let path = home.join(T3_THEMES_RECORD);
    if let Ok(meta) = fs::symlink_metadata(&path)
        && (meta.file_type().is_symlink() || !meta.is_file())
    {
        return Err(io::Error::other(format!(
            "{} is not a regular file",
            path.display()
        )));
    }
    if record.is_empty() {
        match fs::remove_file(&path) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(e),
        }
    } else {
        let mut bytes = serde_json::to_vec_pretty(record).map_err(io::Error::other)?;
        bytes.push(b'\n');
        fsx::write_private(&path, &bytes)
    }
}

/// Rejects symlinks or non-directories on an existing directory path component.
fn check_dir_not_symlink(home: &Path, dir: &Path, noun: &str) -> Result<(), String> {
    match fs::symlink_metadata(dir) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(format!("can't read {}: {e}", display(home, dir))),
        Ok(m) if m.file_type().is_symlink() => Err(format!(
            "{} is a link to another folder; Mixtape leaves it and its {noun} alone",
            display(home, dir)
        )),
        Ok(m) if !m.is_dir() => Err(format!(
            "{} isn't a folder; Mixtape leaves it alone",
            display(home, dir)
        )),
        Ok(_) => Ok(()),
    }
}

/// Plans T3 Code user themes (as regular files) and optional keybindings.
pub(super) fn plan_t3(plan: &mut Plan, home: &Path, desired: &Desired, managed: &[PathBuf]) {
    if !home.join(".t3").exists() {
        return;
    }
    let normalized_managed: Vec<PathBuf> = managed.iter().map(|r| normalize(r)).collect();
    let is_managed = |p: &Path| normalized_managed.iter().any(|r| p.starts_with(r));

    plan_t3_themes(plan, home, desired, &is_managed);
    plan_t3_keybindings(plan, home, desired, &is_managed);
}

fn plan_t3_themes(
    plan: &mut Plan,
    home: &Path,
    desired: &Desired,
    is_managed: &impl Fn(&Path) -> bool,
) {
    let t3_dir = home.join(".t3");
    let userdata_dir = t3_dir.join("userdata");
    let themes_dir = home.join(mixtape_harness::t3::THEMES_DIR);
    for dir in [&t3_dir, &userdata_dir, &themes_dir] {
        if let Err(conflict) = check_dir_not_symlink(home, dir, "T3 Code themes") {
            plan.conflicts.push(conflict);
            return;
        }
    }
    plan.look_for_leftovers(&themes_dir);

    let (old_record_bytes, old_record) = read_themes_record(home);
    let mut next_record = old_record.clone();

    let wanted: BTreeMap<String, &[u8]> = desired
        .t3_themes
        .iter()
        .map(|(slug, bytes)| (format!("{slug}.json"), bytes.as_slice()))
        .collect();
    let wanted_names: BTreeSet<&str> = wanted.keys().map(String::as_str).collect();

    for (filename, wanted_bytes) in &wanted {
        plan_wanted_theme(
            plan,
            home,
            &themes_dir,
            (filename, wanted_bytes),
            (&old_record, &mut next_record),
            is_managed,
        );
    }
    prune_removed_themes(
        plan,
        &themes_dir,
        &wanted_names,
        (&old_record, &mut next_record),
        is_managed,
    );
    prune_stale_builtin_staging(plan, home);
    plan_themes_record(plan, home, old_record_bytes, &old_record, &next_record);
}

fn plan_wanted_theme(
    plan: &mut Plan,
    home: &Path,
    themes_dir: &Path,
    (filename, wanted_bytes): (&str, &[u8]),
    (old_record, next_record): (&BTreeMap<String, String>, &mut BTreeMap<String, String>),
    is_managed: &impl Fn(&Path) -> bool,
) {
    let dest = themes_dir.join(filename);
    let shown = display(home, &dest);
    let wanted_sha = sha256_hex(wanted_bytes);
    let is_builtin = filename == format!("{}.json", crate::builtin_t3::DUAL_SLUG)
        && wanted_bytes == crate::builtin_t3::DUAL_JSON.as_bytes();
    match fs::symlink_metadata(&dest) {
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            plan.ensure_dir(themes_dir);
            plan.actions.push(Action::WriteFile {
                path: dest,
                was: None,
                bytes: wanted_bytes.to_vec(),
                why: "install Mixtape's T3 Code theme",
                keep: false,
                reformats: false,
                replaces: Vec::new(),
                detail: String::new(),
            });
            next_record.insert(filename.to_owned(), wanted_sha);
        }
        Err(e) => plan.conflicts.push(format!("can't read {shown}: {e}")),
        Ok(m) if m.file_type().is_symlink() => match fs::read_link(&dest) {
            Ok(cur) => {
                let resolved = normalize(&themes_dir.join(&cur));
                if is_managed(&resolved) {
                    plan.actions.push(Action::LinkToFile {
                        path: dest,
                        target: resolved,
                        bytes: wanted_bytes.to_vec(),
                    });
                    next_record.insert(filename.to_owned(), wanted_sha);
                } else {
                    plan.conflicts.push(format!(
                        "{shown} links to {}, which Mixtape doesn't manage, so it was left alone",
                        display(home, &resolved)
                    ));
                }
            }
            Err(e) => plan.conflicts.push(format!("can't read {shown}: {e}")),
        },
        Ok(m) if m.is_file() => {
            if m.len() > MAX_FILE {
                if !is_builtin {
                    plan.conflicts.push(format!(
                        "{shown} is your own file, so Mixtape didn't overwrite it"
                    ));
                }
                return;
            }
            let current_bytes = match fs::read(&dest) {
                Ok(b) => b,
                Err(e) => {
                    plan.conflicts.push(format!("can't read {shown}: {e}"));
                    return;
                }
            };
            if current_bytes == wanted_bytes {
                next_record.insert(filename.to_owned(), wanted_sha);
            } else {
                let current_sha = sha256_hex(&current_bytes);
                if old_record.get(filename).is_some_and(|s| s == &current_sha) {
                    plan.actions.push(Action::WriteFile {
                        path: dest,
                        was: Some(current_bytes),
                        bytes: wanted_bytes.to_vec(),
                        why: "update Mixtape's T3 Code theme",
                        keep: false,
                        reformats: false,
                        replaces: Vec::new(),
                        detail: String::new(),
                    });
                    next_record.insert(filename.to_owned(), wanted_sha);
                } else if !is_builtin {
                    plan.conflicts.push(format!(
                        "{shown} is your own file, so Mixtape didn't overwrite it; remove it or run `mxtp themes apply t3` to replace it"
                    ));
                }
            }
        }
        Ok(_) => plan.conflicts.push(format!(
            "{shown} isn't a regular file, so it was left alone"
        )),
    }
}

fn prune_removed_themes(
    plan: &mut Plan,
    themes_dir: &Path,
    wanted_names: &BTreeSet<&str>,
    (old_record, next_record): (&BTreeMap<String, String>, &mut BTreeMap<String, String>),
    is_managed: &impl Fn(&Path) -> bool,
) {
    let mut existing_names: Vec<String> = fs::read_dir(themes_dir)
        .into_iter()
        .flatten()
        .flatten()
        .filter_map(|e| e.file_name().into_string().ok())
        .filter(|n| !n.starts_with('.'))
        .collect();
    existing_names.sort();
    for name in existing_names {
        if wanted_names.contains(name.as_str()) {
            continue;
        }
        let path = themes_dir.join(&name);
        match fs::symlink_metadata(&path) {
            Ok(m) if m.file_type().is_symlink() => {
                if let Ok(cur) = fs::read_link(&path) {
                    let resolved = normalize(&themes_dir.join(&cur));
                    if is_managed(&resolved) {
                        plan.actions.push(Action::RemoveLink {
                            path,
                            target: resolved,
                        });
                        next_record.remove(&name);
                    }
                }
            }
            Ok(m) if m.is_file() && m.len() <= MAX_FILE => {
                let tracked_sha = old_record.get(&name).map(String::as_str);
                let legacy_sha = crate::builtin_t3::legacy_split_sha_for_filename(&name);
                if tracked_sha.is_some() || legacy_sha.is_some() {
                    if let Ok(current_bytes) = fs::read(&path) {
                        let current_sha = sha256_hex(&current_bytes);
                        if tracked_sha.is_some_and(|s| s == current_sha)
                            || legacy_sha.is_some_and(|s| s == current_sha)
                        {
                            plan.actions.push(Action::RemoveFile {
                                path,
                                was: current_bytes,
                                keep: false,
                            });
                        }
                    }
                    next_record.remove(&name);
                }
            }
            _ => {}
        }
    }
    next_record.retain(|name, _| {
        wanted_names.contains(name.as_str())
            || (crate::builtin_t3::legacy_split_sha_for_filename(name).is_none()
                && themes_dir.join(name).exists())
    });
}

/// Removes stale legacy `mixtape-light.json` and `mixtape-dark.json` staging files under
/// `~/.local/share/mixtape/builtin-t3-themes/` left behind by older builds.
fn prune_stale_builtin_staging(plan: &mut Plan, home: &Path) {
    let mut cur = home.to_path_buf();
    for segment in [".local", "share", "mixtape", "builtin-t3-themes"] {
        cur.push(segment);
        let Ok(meta) = fs::symlink_metadata(&cur) else {
            return;
        };
        if meta.file_type().is_symlink() || !meta.is_dir() {
            return;
        }
    }
    let staging_dir = cur;
    for (slug, _) in crate::builtin_t3::LEGACY_SPLIT_THEMES {
        let stale = staging_dir.join(format!("{slug}.json"));
        if let Ok(m) = fs::symlink_metadata(&stale)
            && !m.file_type().is_symlink()
            && m.is_file()
            && m.len() <= MAX_FILE
            && let Ok(bytes) = fs::read(&stale)
        {
            plan.actions.push(Action::RemoveFile {
                path: stale,
                was: bytes,
                keep: false,
            });
        }
    }
}

fn plan_themes_record(
    plan: &mut Plan,
    home: &Path,
    old_record_bytes: Option<Vec<u8>>,
    old_record: &BTreeMap<String, String>,
    next_record: &BTreeMap<String, String>,
) {
    if next_record == old_record {
        return;
    }
    let record_path = home.join(T3_THEMES_RECORD);
    if next_record.is_empty() {
        if let Some(was) = old_record_bytes {
            plan.actions.push(Action::RemoveFile {
                path: record_path,
                was,
                keep: false,
            });
        }
    } else {
        let mut bytes = serde_json::to_vec_pretty(next_record).unwrap_or_default();
        bytes.push(b'\n');
        plan.ensure_dir(record_path.parent().unwrap_or(home));
        plan.actions.push(Action::WriteFile {
            path: record_path,
            was: old_record_bytes,
            bytes,
            why: "remember which T3 Code themes are Mixtape's",
            keep: false,
            reformats: false,
            replaces: Vec::new(),
            detail: String::new(),
        });
    }
}

fn plan_t3_keybindings(
    plan: &mut Plan,
    home: &Path,
    desired: &Desired,
    is_managed: &impl Fn(&Path) -> bool,
) {
    let dest = home.join(mixtape_harness::t3::KEYBINDINGS_FILE);
    let parent = dest.parent().unwrap_or(home);
    let shown = display(home, &dest);
    match &desired.t3_keybindings {
        None => {
            if !desired.t3_keybindings_invalid
                && let Ok(meta) = fs::symlink_metadata(&dest)
                && meta.file_type().is_symlink()
                && let Ok(target) = fs::read_link(&dest)
            {
                let resolved = normalize(&parent.join(&target));
                if is_managed(&resolved) {
                    plan.actions.push(Action::RemoveLink {
                        path: dest,
                        target: resolved,
                    });
                }
            }
        }
        Some(source) => {
            let source = normalize(source);
            plan.look_for_leftovers(parent);
            match fs::symlink_metadata(&dest) {
                Err(e) if e.kind() == io::ErrorKind::NotFound => {
                    plan.ensure_dir(parent);
                    plan.actions.push(Action::CreateLink {
                        path: dest,
                        target: source,
                    });
                }
                Err(e) => plan.conflicts.push(format!("can't read {shown}: {e}")),
                Ok(m) if m.file_type().is_symlink() => match fs::read_link(&dest) {
                    Ok(cur) => {
                        let resolved = normalize(&parent.join(&cur));
                        if resolved == source {
                        } else if is_managed(&resolved) {
                            plan.actions.push(Action::ReplaceLink {
                                path: dest,
                                from: resolved,
                                to: source,
                            });
                        } else {
                            plan.conflicts.push(format!(
                                "{shown} links to {}, which Mixtape doesn't manage, so it was left alone",
                                display(home, &resolved)
                            ));
                        }
                    }
                    Err(e) => plan.conflicts.push(format!("can't read {shown}: {e}")),
                },
                Ok(m) if m.is_file() => {
                    if let Some(was) = same_file(&dest, &source) {
                        plan.actions.push(Action::FileToLink {
                            path: dest,
                            was,
                            target: source,
                            keep: false,
                        });
                    } else {
                        plan.conflicts.push(format!(
                            "{shown} is your own file, so Mixtape left it alone; move your bindings into t3/keybindings.json or remove it there to let Mixtape manage it"
                        ));
                    }
                }
                Ok(_) => plan.conflicts.push(format!(
                    "{shown} isn't a regular file, so it was left alone"
                )),
            }
        }
    }
}
