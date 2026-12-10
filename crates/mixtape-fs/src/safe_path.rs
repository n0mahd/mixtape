//! Symlink-refusing path checks, `O_NOFOLLOW` bounded regular-file reads, and atomic JSON
//! object patching for files outside a `cap-std` sandbox.

use std::fs;
use std::io;
use std::os::unix::fs::{MetadataExt as _, OpenOptionsExt as _};
use std::path::{Component, Path};

use serde_json::{Map, Value};

use crate::atomic::{read_capped_from, write_atomic};

fn validate_relative_components<'a>(
    anchor: &Path,
    target: &'a Path,
    expect_dir: bool,
) -> io::Result<Vec<&'a std::ffi::OsStr>> {
    let rel = target.strip_prefix(anchor).map_err(|_| {
        io::Error::new(
            io::ErrorKind::InvalidInput,
            format!(
                "internal path error: {} is outside {}",
                target.display(),
                anchor.display()
            ),
        )
    })?;
    let mut comps = Vec::new();
    for comp in rel.components() {
        match comp {
            Component::Normal(part) => comps.push(part),
            Component::CurDir => {}
            Component::ParentDir => {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidInput,
                    format!(
                        "internal path error: {} contains parent traversal",
                        target.display()
                    ),
                ));
            }
            Component::RootDir | Component::Prefix(_) => {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidInput,
                    format!(
                        "internal path error: {} contains root or prefix component",
                        target.display()
                    ),
                ));
            }
        }
    }
    if comps.is_empty() && !expect_dir {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            format!(
                "{} is a directory, not a regular file; refusing to modify it",
                anchor.display()
            ),
        ));
    }
    Ok(comps)
}

/// Verifies that `target` lies inside `anchor` and that neither `anchor` nor any existing
/// component along `anchor..=target` is a symlink or wrong file type.
///
/// Returns `Ok(true)` if `target` exists with the expected kind (`dir` when `expect_dir`,
/// regular file otherwise), `Ok(false)` if `anchor` or an intermediate/final component does
/// not exist yet, or an error on any symlink, path escape, or wrong file type.
///
/// # Errors
/// `target` is outside `anchor`, a component along the path is a symlink or has the wrong
/// file type, or `symlink_metadata` fails with an error other than `NotFound`.
pub fn check_no_symlinks_along(anchor: &Path, target: &Path, expect_dir: bool) -> io::Result<bool> {
    // Validate every component of `rel` up front before touching the filesystem so a
    // missing anchor or non-existent intermediate directory can never short-circuit past
    // `..` traversal or root/prefix components.
    let comps = validate_relative_components(anchor, target, expect_dir)?;

    let mut cur = anchor.to_path_buf();
    match fs::symlink_metadata(&cur) {
        Ok(m) if m.file_type().is_symlink() => {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                format!("{} is a symlink; refusing to modify it", cur.display()),
            ));
        }
        Ok(m) if !m.is_dir() => {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                format!(
                    "{} is not a directory; refusing to modify it",
                    cur.display()
                ),
            ));
        }
        Ok(_) => {}
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(false),
        Err(e) => return Err(e),
    }

    for (idx, comp) in comps.iter().enumerate() {
        cur.push(comp);
        let is_last = idx + 1 == comps.len();
        match fs::symlink_metadata(&cur) {
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(false),
            Err(e) => return Err(e),
            Ok(m) if m.file_type().is_symlink() => {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidInput,
                    format!("{} is a symlink; refusing to modify it", cur.display()),
                ));
            }
            Ok(m) => {
                if !is_last || expect_dir {
                    if !m.is_dir() {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidInput,
                            format!(
                                "{} is not a directory; refusing to modify it",
                                cur.display()
                            ),
                        ));
                    }
                } else if !m.is_file() {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidInput,
                        format!(
                            "{} is not a regular file; refusing to modify it",
                            cur.display()
                        ),
                    ));
                }
            }
        }
    }
    Ok(true)
}

/// Opens `path` without following symlinks on its parent directory or final path
/// (`O_NOFOLLOW | O_NONBLOCK`), verifies the target is a regular file with matching
/// `(dev, ino)` between `symlink_metadata` and the opened descriptor, and reads at most
/// `max_bytes` bytes.
///
/// # Errors
/// `path` or its parent directory is a symlink or wrong file type (`InvalidInput`),
/// `path` changed while opening (`InvalidInput`), exceeds `max_bytes` (`FileTooLarge`),
/// or fails to open/read.
pub fn read_bounded_regular(path: &Path, max_bytes: u64) -> io::Result<Vec<u8>> {
    let parent = match path.parent() {
        Some(p) if !p.as_os_str().is_empty() => p,
        _ => Path::new("."),
    };
    let pmeta = fs::symlink_metadata(parent)?;
    if pmeta.file_type().is_symlink() || !pmeta.is_dir() {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            format!(
                "{} is a symlink or not a directory; refusing to read inside it",
                parent.display()
            ),
        ));
    }
    let lmeta = fs::symlink_metadata(path)?;
    if lmeta.file_type().is_symlink() || !lmeta.is_file() {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            format!("{} must be a regular file, not a symlink", path.display()),
        ));
    }
    if lmeta.len() > max_bytes {
        return Err(io::Error::new(
            io::ErrorKind::FileTooLarge,
            format!("{} exceeds {max_bytes} bytes", path.display()),
        ));
    }
    let file = fs::OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
        .open(path)
        .map_err(|e| {
            if e.raw_os_error() == Some(libc::ELOOP) {
                io::Error::new(
                    io::ErrorKind::InvalidInput,
                    format!("{} is a symlink; refusing to read it", path.display()),
                )
            } else {
                e
            }
        })?;
    let fmeta = file.metadata()?;
    if !fmeta.is_file() || fmeta.dev() != lmeta.dev() || fmeta.ino() != lmeta.ino() {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            format!("{} changed or is not a regular file", path.display()),
        ));
    }
    if fmeta.len() > max_bytes {
        return Err(io::Error::new(
            io::ErrorKind::FileTooLarge,
            format!("{} exceeds {max_bytes} bytes", path.display()),
        ));
    }
    read_capped_from(file, max_bytes)
}

/// Loads a JSON object from `path` (bounded to `max_bytes`, refusing symlinks along
/// `anchor..=path`), passes the map to `mutate`, and writes the pretty-printed result
/// atomically (with trailing newline) only when the bytes actually change.
///
/// Returns `Ok(true)` if the file was written, or `Ok(false)` if unchanged.
///
/// # Errors
/// Symlink or path-escape violation, oversized file, invalid JSON or non-object top level,
/// error returned by `mutate`, or atomic write failure.
pub fn patch_json_object_atomic<F>(
    anchor: &Path,
    path: &Path,
    max_bytes: u64,
    mutate: F,
) -> io::Result<bool>
where
    F: FnOnce(&mut Map<String, Value>) -> io::Result<()>,
{
    let existed = check_no_symlinks_along(anchor, path, false)?;
    let (mut map, original) = if existed {
        let bytes = read_bounded_regular(path, max_bytes)?;
        let value: Value = serde_json::from_slice(&bytes).map_err(|e| {
            io::Error::new(
                io::ErrorKind::InvalidData,
                format!("{} isn't valid JSON: {e}", path.display()),
            )
        })?;
        let map = value.as_object().cloned().ok_or_else(|| {
            io::Error::new(
                io::ErrorKind::InvalidData,
                format!("{} must contain a top-level JSON object", path.display()),
            )
        })?;
        (map, Some(bytes))
    } else {
        (Map::new(), None)
    };

    mutate(&mut map)?;

    let mut rendered = serde_json::to_vec_pretty(&Value::Object(map))
        .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
    rendered.push(b'\n');
    if original.as_deref() == Some(rendered.as_slice()) {
        return Ok(false);
    }

    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent)?;
    }
    let _ = check_no_symlinks_along(anchor, path, false)?;
    write_atomic(path, &rendered, None)?;
    Ok(true)
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::symlink;

    use super::*;

    #[test]
    fn check_no_symlinks_along_rejects_symlinks_and_escape() {
        let tmp = tempfile::tempdir().unwrap();
        let anchor = tmp.path();
        let real_dir = anchor.join("real");
        fs::create_dir_all(&real_dir).unwrap();
        let link_dir = anchor.join("link");
        symlink(&real_dir, &link_dir).unwrap();

        assert!(!check_no_symlinks_along(anchor, &real_dir.join("missing.json"), false).unwrap());
        assert!(check_no_symlinks_along(anchor, &real_dir, true).unwrap());
        assert_eq!(
            check_no_symlinks_along(anchor, &link_dir.join("a.json"), false)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            check_no_symlinks_along(&real_dir, &anchor.join("outside.json"), false)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            check_no_symlinks_along(anchor, &real_dir.join("../escape.json"), false)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            check_no_symlinks_along(anchor, anchor, false)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
    }

    #[test]
    fn read_bounded_regular_refuses_symlinks_dirs_and_oversized_files() {
        let tmp = tempfile::tempdir().unwrap();
        let real = tmp.path().join("data.json");
        fs::write(&real, b"0123456789").unwrap();
        let link = tmp.path().join("link.json");
        symlink(&real, &link).unwrap();

        assert_eq!(read_bounded_regular(&real, 10).unwrap(), b"0123456789");
        assert_eq!(
            read_bounded_regular(&real, 9).unwrap_err().kind(),
            io::ErrorKind::FileTooLarge
        );
        assert_eq!(
            read_bounded_regular(&link, 100).unwrap_err().kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            read_bounded_regular(tmp.path(), 100).unwrap_err().kind(),
            io::ErrorKind::InvalidInput
        );
        let dir_link = tmp.path().join("dir-link");
        symlink(tmp.path(), &dir_link).unwrap();
        assert_eq!(
            read_bounded_regular(&dir_link.join("data.json"), 100)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
    }

    #[test]
    fn patch_json_object_atomic_creates_updates_and_skips_unchanged() {
        let tmp = tempfile::tempdir().unwrap();
        let settings = tmp.path().join("sub/settings.json");

        let wrote = patch_json_object_atomic(tmp.path(), &settings, 4096, |map| {
            map.insert("theme".into(), Value::String("mixtape".into()));
            Ok(())
        })
        .unwrap();
        assert!(wrote);

        let unchanged = patch_json_object_atomic(tmp.path(), &settings, 4096, |map| {
            map.insert("theme".into(), Value::String("mixtape".into()));
            Ok(())
        })
        .unwrap();
        assert!(!unchanged);

        let updated = patch_json_object_atomic(tmp.path(), &settings, 4096, |map| {
            map.insert("mode".into(), Value::String("dark".into()));
            Ok(())
        })
        .unwrap();
        assert!(updated);
        let parsed: Value = serde_json::from_slice(&fs::read(&settings).unwrap()).unwrap();
        assert_eq!(parsed["theme"], "mixtape");
        assert_eq!(parsed["mode"], "dark");
    }

    #[test]
    fn check_no_symlinks_along_rejects_traversal_past_missing_dirs_and_missing_anchor() {
        let tmp = tempfile::tempdir().unwrap();
        let anchor = tmp.path().join("anchor");
        fs::create_dir_all(&anchor).unwrap();

        // Missing intermediate component before `..` must still be rejected.
        assert_eq!(
            check_no_symlinks_along(&anchor, &anchor.join("missing/../../escape.json"), false)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            check_no_symlinks_along(&anchor, &anchor.join("missing/../../escape"), true)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );

        // Missing anchor itself must still reject `..` traversal and empty non-dir target.
        let missing_anchor = tmp.path().join("does-not-exist");
        assert_eq!(
            check_no_symlinks_along(
                &missing_anchor,
                &missing_anchor.join("../escape.json"),
                false
            )
            .unwrap_err()
            .kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            check_no_symlinks_along(
                &missing_anchor,
                &missing_anchor.join("sub/../../escape.json"),
                false
            )
            .unwrap_err()
            .kind(),
            io::ErrorKind::InvalidInput
        );
        assert_eq!(
            check_no_symlinks_along(&missing_anchor, &missing_anchor, false)
                .unwrap_err()
                .kind(),
            io::ErrorKind::InvalidInput
        );
        assert!(!check_no_symlinks_along(&missing_anchor, &missing_anchor, true).unwrap());
    }

    #[test]
    fn patch_json_object_atomic_refuses_to_create_directories_outside_anchor() {
        let tmp = tempfile::tempdir().unwrap();
        let anchor = tmp.path().join("anchor");
        fs::create_dir_all(&anchor).unwrap();

        let outside_dir = tmp.path().join("escaped_dir");
        let escape_via_missing = anchor.join("missing/../../escaped_dir/escape.json");
        let err = patch_json_object_atomic(&anchor, &escape_via_missing, 4096, |map| {
            map.insert("pwned".into(), Value::Bool(true));
            Ok(())
        })
        .unwrap_err();
        assert_eq!(err.kind(), io::ErrorKind::InvalidInput);
        assert!(!outside_dir.exists());

        let missing_anchor = tmp.path().join("missing_anchor");
        let escape_from_missing_anchor = missing_anchor.join("../escaped_dir/escape.json");
        let err =
            patch_json_object_atomic(&missing_anchor, &escape_from_missing_anchor, 4096, |map| {
                map.insert("pwned".into(), Value::Bool(true));
                Ok(())
            })
            .unwrap_err();
        assert_eq!(err.kind(), io::ErrorKind::InvalidInput);
        assert!(!outside_dir.exists());
        assert!(!missing_anchor.exists());
    }
}
