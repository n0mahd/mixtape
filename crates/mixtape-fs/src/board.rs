//! Symlink-refused, bounded local filesystem readers for the Mixtape Live Work Board:
//! `.t3-project/board.md`, T3 `environment-id`, and preview attachment path resolution.

use std::fs;
use std::os::unix::fs::{MetadataExt as _, OpenOptionsExt as _};
use std::path::{Path, PathBuf};

use mixtape_core::board::{ParsedBoardMd, is_valid_attachment_id, is_valid_t3_id, parse_board_md};

use crate::atomic::read_capped_from;
use crate::safe_path::read_bounded_regular;

/// Maximum byte size accepted when reading `<workspace>/.t3-project/board.md`.
pub const MAX_BOARD_MD_BYTES: u64 = 256 * 1024;
/// Maximum byte size accepted when reading `<t3_userdata_dir>/environment-id`.
pub const MAX_ENVIRONMENT_ID_BYTES: u64 = 128;
/// Maximum byte size accepted for an HTML preview attachment.
pub const MAX_HTML_PREVIEW_BYTES: u64 = 2 * 1024 * 1024;
/// Maximum byte size accepted for an image preview attachment (`png`/`jpg`/`jpeg`/`webp`).
pub const MAX_IMAGE_PREVIEW_BYTES: u64 = 4 * 1024 * 1024;

/// Safely reads, parses, and secret-redacts `<workspace_root>/.t3-project/board.md`.
///
/// Refuses symlinks on both `.t3-project` and `board.md`, requires a regular file opened
/// with `O_NOFOLLOW | O_NONBLOCK`, enforces [`MAX_BOARD_MD_BYTES`], parses via
/// [`mixtape_core::board::parse_board_md`], and redacts secrets before returning.
#[must_use]
pub fn read_project_board(workspace_root: &Path) -> Option<ParsedBoardMd> {
    let t3_dir = workspace_root.join(".t3-project");
    let dir_meta = fs::symlink_metadata(&t3_dir).ok()?;
    if dir_meta.file_type().is_symlink() || !dir_meta.is_dir() {
        return None;
    }

    let board_path = t3_dir.join("board.md");
    let bytes = read_bounded_regular(&board_path, MAX_BOARD_MD_BYTES).ok()?;
    let text = String::from_utf8(bytes).ok()?;
    let mut parsed = parse_board_md(&text);
    parsed.sanitize();
    Some(parsed)
}

/// Safely reads `<t3_userdata_dir>/environment-id` without following symlinks on either
/// directory or file, enforces [`MAX_ENVIRONMENT_ID_BYTES`], trims whitespace, and
/// validates with [`is_valid_t3_id`].
#[must_use]
pub fn read_environment_id(t3_userdata_dir: &Path) -> Option<String> {
    let normalized_dir: PathBuf = t3_userdata_dir.components().collect();
    if normalized_dir.as_os_str().is_empty() {
        return None;
    }
    let dir_meta = fs::symlink_metadata(&normalized_dir).ok()?;
    if dir_meta.file_type().is_symlink() || !dir_meta.is_dir() {
        return None;
    }

    let env_path = normalized_dir.join("environment-id");
    let bytes = read_bounded_regular(&env_path, MAX_ENVIRONMENT_ID_BYTES).ok()?;
    let raw = String::from_utf8(bytes).ok()?;
    let trimmed = raw.trim();
    is_valid_t3_id(trimmed).then(|| trimmed.to_owned())
}

fn open_verified_attachment(
    attachments_dir: &Path,
    attachment_id: &str,
    ext: &str,
) -> Option<(PathBuf, fs::File, u64)> {
    if !is_valid_attachment_id(attachment_id) {
        return None;
    }
    let max_bytes = match ext {
        "html" => MAX_HTML_PREVIEW_BYTES,
        "png" | "jpg" | "jpeg" | "webp" => MAX_IMAGE_PREVIEW_BYTES,
        _ => return None,
    };

    // Strip any trailing `/` or `/.` so POSIX `lstat` inspects the directory entry itself
    // rather than following a symlinked directory.
    let normalized_dir: PathBuf = attachments_dir.components().collect();
    if normalized_dir.as_os_str().is_empty() {
        return None;
    }
    let candidate = normalized_dir.join(format!("{attachment_id}.{ext}"));
    let parent = match candidate.parent() {
        Some(p) if !p.as_os_str().is_empty() => p,
        _ => Path::new("."),
    };
    let dir_meta = fs::symlink_metadata(parent).ok()?;
    if dir_meta.file_type().is_symlink() || !dir_meta.is_dir() {
        return None;
    }

    let lmeta = fs::symlink_metadata(&candidate).ok()?;
    if lmeta.file_type().is_symlink() || !lmeta.is_file() || lmeta.len() > max_bytes {
        return None;
    }

    let file = fs::OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
        .open(&candidate)
        .ok()?;
    let fmeta = file.metadata().ok()?;
    if !fmeta.is_file()
        || fmeta.dev() != lmeta.dev()
        || fmeta.ino() != lmeta.ino()
        || fmeta.len() > max_bytes
    {
        return None;
    }

    Some((candidate, file, max_bytes))
}

/// Validates and resolves `<attachments_dir>/<attachment_id>.<ext>` fail-closed.
///
/// Enforces:
/// - [`is_valid_attachment_id`] on `attachment_id`
/// - strict extension allowlist (`"html"`, `"png"`, `"jpg"`, `"jpeg"`, `"webp"`)
/// - symlink refusal on both `attachments_dir` (normalized without trailing `/`) and the
///   target file (`symlink_metadata` + `O_NOFOLLOW | O_NONBLOCK` + `(dev, ino)` match)
/// - regular file check and strict size cap ([`MAX_HTML_PREVIEW_BYTES`] for HTML,
///   [`MAX_IMAGE_PREVIEW_BYTES`] for images)
///
/// Prefer [`read_attachment_bytes`] when reading attachment content so the bytes come
/// directly from the verified file descriptor without a re-open TOCTOU window.
#[must_use]
pub fn resolve_attachment_path(
    attachments_dir: &Path,
    attachment_id: &str,
    ext: &str,
) -> Option<PathBuf> {
    open_verified_attachment(attachments_dir, attachment_id, ext).map(|(path, _, _)| path)
}

/// Validates, opens (`O_NOFOLLOW | O_NONBLOCK`), and reads `<attachments_dir>/<attachment_id>.<ext>`
/// directly from the verified regular-file descriptor with the strict size cap
/// ([`MAX_HTML_PREVIEW_BYTES`] for HTML, [`MAX_IMAGE_PREVIEW_BYTES`] for images), eliminating
/// re-open TOCTOU races.
#[must_use]
pub fn read_attachment_bytes(
    attachments_dir: &Path,
    attachment_id: &str,
    ext: &str,
) -> Option<Vec<u8>> {
    let (_, file, max_bytes) = open_verified_attachment(attachments_dir, attachment_id, ext)?;
    read_capped_from(file, max_bytes).ok()
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::symlink;

    use mixtape_core::board::WorkstreamPhase;

    use super::*;

    #[test]
    fn read_project_board_parses_redacts_and_refuses_symlinks_or_oversized() {
        let tmp = tempfile::tempdir().unwrap();
        let ws = tmp.path().join("repo");
        let t3_dir = ws.join(".t3-project");
        fs::create_dir_all(&t3_dir).unwrap();
        let board_file = t3_dir.join("board.md");
        fs::write(
            &board_file,
            "## Waiting on You\n- **Rotate:** key ghp_1234567890abcdef1234567890abcdef [choices: Now | Later]\n\n## Merged (Awaiting Live Deploy)\n| ID | Task | PR / Commit | Notes |\n|---|---|---|---|\n| T-1 | Ship core | #135 | Awaiting deploy |\n",
        )
        .unwrap();

        let parsed = read_project_board(&ws).expect("should read valid board.md");
        assert_eq!(parsed.waiting_on_you.len(), 1);
        assert!(
            !parsed.waiting_on_you[0]
                .detail
                .as_deref()
                .unwrap()
                .contains("ghp_")
        );
        assert_eq!(parsed.waiting_on_you[0].choices, vec!["Now", "Later"]);
        assert_eq!(parsed.workstreams.len(), 1);
        assert_eq!(
            parsed.workstreams[0].phase,
            WorkstreamPhase::MergedAwaitingDeploy
        );

        // Symlinked board.md is refused.
        let outside = tmp.path().join("outside.md");
        fs::write(&outside, "## Waiting on You\n- **Outside:** leak\n").unwrap();
        fs::remove_file(&board_file).unwrap();
        symlink(&outside, &board_file).unwrap();
        assert_eq!(read_project_board(&ws), None);

        // Symlinked .t3-project dir is refused.
        let ws_sym = tmp.path().join("repo-sym");
        fs::create_dir_all(&ws_sym).unwrap();
        let real_t3 = tmp.path().join("real-t3");
        fs::create_dir_all(&real_t3).unwrap();
        fs::write(
            real_t3.join("board.md"),
            "## Waiting on You\n- **Hi:** ok\n",
        )
        .unwrap();
        symlink(&real_t3, ws_sym.join(".t3-project")).unwrap();
        assert_eq!(read_project_board(&ws_sym), None);

        // Oversized board.md is refused.
        let ws_big = tmp.path().join("repo-big");
        fs::create_dir_all(ws_big.join(".t3-project")).unwrap();
        fs::write(
            ws_big.join(".t3-project/board.md"),
            vec![b'a'; usize::try_from(MAX_BOARD_MD_BYTES).unwrap() + 1],
        )
        .unwrap();
        assert_eq!(read_project_board(&ws_big), None);
    }

    #[test]
    fn read_environment_id_validates_and_refuses_symlinks_or_bad_ids() {
        let tmp = tempfile::tempdir().unwrap();
        let userdata = tmp.path().join("userdata");
        fs::create_dir_all(&userdata).unwrap();
        let env_file = userdata.join("environment-id");

        fs::write(&env_file, "  env-abc-123\n").unwrap();
        assert_eq!(
            read_environment_id(&userdata).as_deref(),
            Some("env-abc-123")
        );

        // Leading `-` or traversal is refused.
        for bad in ["-flag", "../escape", "has space", "a/b", ""] {
            fs::write(&env_file, bad).unwrap();
            assert_eq!(read_environment_id(&userdata), None, "case {bad:?}");
        }

        // Oversized file is refused.
        fs::write(
            &env_file,
            "a".repeat(usize::try_from(MAX_ENVIRONMENT_ID_BYTES).unwrap() + 1),
        )
        .unwrap();
        assert_eq!(read_environment_id(&userdata), None);

        // Symlinked environment-id file is refused.
        let outside = tmp.path().join("real-env");
        fs::write(&outside, "env-ok").unwrap();
        fs::remove_file(&env_file).unwrap();
        symlink(&outside, &env_file).unwrap();
        assert_eq!(read_environment_id(&userdata), None);

        // Symlinked userdata directory is refused.
        let link_dir = tmp.path().join("userdata-link");
        symlink(&userdata, &link_dir).unwrap();
        fs::remove_file(&env_file).unwrap();
        fs::write(&env_file, "env-ok").unwrap();
        assert_eq!(read_environment_id(&link_dir), None);
    }

    #[test]
    fn resolve_attachment_path_enforces_allowlist_symlinks_and_size_caps() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("attachments");
        fs::create_dir_all(&dir).unwrap();

        let html = dir.join("att_01.html");
        fs::write(&html, b"<h1>Preview</h1>").unwrap();
        assert_eq!(
            resolve_attachment_path(&dir, "att_01", "html"),
            Some(html.clone())
        );

        for ext in ["png", "jpg", "jpeg", "webp"] {
            let img = dir.join(format!("img-1.{ext}"));
            fs::write(&img, b"imgdata").unwrap();
            assert_eq!(
                resolve_attachment_path(&dir, "img-1", ext),
                Some(img),
                "ext {ext}"
            );
        }

        // Disallowed extensions and bad attachment IDs fail closed.
        fs::write(dir.join("att_01.svg"), b"<svg/>").unwrap();
        assert_eq!(resolve_attachment_path(&dir, "att_01", "svg"), None);
        assert_eq!(resolve_attachment_path(&dir, "att_01", "HTML"), None);
        assert_eq!(resolve_attachment_path(&dir, "../att_01", "html"), None);
        assert_eq!(resolve_attachment_path(&dir, "att.01", "html"), None);

        // Symlinked attachment file is refused.
        let link_file = dir.join("sym_01.html");
        symlink(&html, &link_file).unwrap();
        assert_eq!(resolve_attachment_path(&dir, "sym_01", "html"), None);

        // Symlinked attachments directory is refused — both with and without a trailing `/`.
        let link_dir = tmp.path().join("attachments-link");
        symlink(&dir, &link_dir).unwrap();
        assert_eq!(resolve_attachment_path(&link_dir, "att_01", "html"), None);
        let link_dir_trailing = PathBuf::from(format!("{}/", link_dir.display()));
        assert_eq!(
            resolve_attachment_path(&link_dir_trailing, "att_01", "html"),
            None
        );
        assert_eq!(
            read_attachment_bytes(&link_dir_trailing, "att_01", "html"),
            None
        );

        // `read_attachment_bytes` reads directly from the verified descriptor and honors caps.
        assert_eq!(
            read_attachment_bytes(&dir, "att_01", "html").as_deref(),
            Some(b"<h1>Preview</h1>".as_slice())
        );
        assert_eq!(
            read_attachment_bytes(&dir, "img-1", "png").as_deref(),
            Some(b"imgdata".as_slice())
        );
        assert_eq!(read_attachment_bytes(&dir, "sym_01", "html"), None);
        assert_eq!(read_attachment_bytes(&dir, "-flag", "html"), None);

        // Directory with matching filename is refused.
        fs::create_dir_all(dir.join("dir_as_file.png")).unwrap();
        assert_eq!(resolve_attachment_path(&dir, "dir_as_file", "png"), None);
        assert_eq!(read_attachment_bytes(&dir, "dir_as_file", "png"), None);

        // Oversized HTML and oversized image are refused.
        let big_html = dir.join("big_html.html");
        fs::File::create(&big_html)
            .unwrap()
            .set_len(MAX_HTML_PREVIEW_BYTES + 1)
            .unwrap();
        assert_eq!(resolve_attachment_path(&dir, "big_html", "html"), None);
        assert_eq!(read_attachment_bytes(&dir, "big_html", "html"), None);

        let big_img = dir.join("big_img.png");
        fs::File::create(&big_img)
            .unwrap()
            .set_len(MAX_IMAGE_PREVIEW_BYTES + 1)
            .unwrap();
        assert_eq!(resolve_attachment_path(&dir, "big_img", "png"), None);
        assert_eq!(read_attachment_bytes(&dir, "big_img", "png"), None);
    }
}
