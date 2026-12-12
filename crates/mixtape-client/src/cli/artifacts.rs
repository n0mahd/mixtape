//! `mxtp artifacts …`: publish a folder, a page, a Markdown file or a `.zip` to the
//! hub's Artifacts and manage them (decision 0111).
//!
//! With the CLI token (`mxtp login`) every command is the owner's. Without one, a paired
//! machine's own token is used and the hub treats the caller as an agent: it may publish,
//! promote what only the owner sees, and read and answer comments; who sees an artifact,
//! share links, domains and deleting stay the owner's.

use std::collections::BTreeMap;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

use mixtape_core::artifacts::limits::{MAX_FILE_BYTES, MAX_FILES_PER_VERSION, MAX_VERSION_BYTES};
use mixtape_core::artifacts::{BlobId, CONFIG_FILES, VersionManifest};
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};

use super::{
    Args, Io, USAGE, arr, done, get_render, is_true, list_get, need, pct_encode, print_json, seg,
    str_list, text,
};

/// A folder or file entry that never goes up.
const SKIPPED: &[&str] = &[".git", ".DS_Store", "__MACOSX"];

/// The largest `.zip` or download the CLI handles.
const MAX_DOWNLOAD: u64 = MAX_VERSION_BYTES + (8 << 20);

/// Runs one `mxtp artifacts` command.
///
/// # Errors
/// The arguments don't make a command, a file can't be read, or the hub refused.
pub(super) fn run(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    match a.word(0).unwrap_or("") {
        "publish" | "import" => publish(io, a),
        "list" | "" => list(io, a),
        "show" => show(io, a, false),
        "versions" => show(io, a, true),
        "promote" => {
            let slug = slug(a)?;
            let v = number(need(a, 2, "version")?)?;
            promote(io, a, &slug, v)
        }
        "rollback" => rollback(io, a),
        "export" => export(io, a),
        "pull" => pull(io, a),
        "comments" => comments(io, a),
        "reply" => reply(io, a),
        "share" => share(io, a),
        "shares" => shares(io, a),
        "unshare" => {
            let slug = slug(a)?;
            let id = seg(need(a, 2, "share id")?, "share")?;
            let v = io.call(
                "POST",
                &format!("/api/admin/artifacts/{slug}/shares/{id}/revoke"),
                None,
            )?;
            done(io, a, &v, &format!("Revoked share link {id} of {slug}."))
        }
        "visibility" => {
            let slug = slug(a)?;
            let to = match need(a, 2, "visibility (private or public)")? {
                v @ ("private" | "public") => v,
                other => return Err(format!("{other:?} isn't private or public")),
            };
            let v = io.call(
                "POST",
                &format!("/api/admin/artifacts/{slug}/visibility"),
                Some(&json!({ "visibility": to })),
            )?;
            done(io, a, &v, &format!("{slug} is now {to}."))
        }
        "domains" => domains(io, a),
        "delete" | "restore" => {
            let verb = a.word(0).unwrap_or("");
            let slug = slug(a)?;
            let v = io.call("POST", &format!("/api/admin/artifacts/{slug}/{verb}"), None)?;
            let label = if verb == "delete" {
                "Deleted"
            } else {
                "Restored"
            };
            done(io, a, &v, &format!("{label} {slug}."))
        }
        other => Err(format!(
            "unknown command: mxtp artifacts {other}\nusage:\n{USAGE}"
        )),
    }
}

/// `mxtp settings artifacts on|off`.
///
/// # Errors
/// Not `on` or `off`, or the hub refused.
pub(super) fn switch(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let on = match a
        .word(1)
        .ok_or("say on or off: mxtp settings artifacts on|off")?
    {
        "on" => true,
        "off" => false,
        other => return Err(format!("{other:?} isn't on or off")),
    };
    let v = io.call(
        "POST",
        "/api/admin/settings/artifacts",
        Some(&json!({ "enabled": on })),
    )?;
    let msg = text(&v, "message");
    let line = if msg.is_empty() {
        if on {
            "Artifacts is on."
        } else {
            "Artifacts is off."
        }
    } else {
        msg
    };
    done(io, a, &v, line)
}

fn slug(a: &Args) -> Result<String, String> {
    let raw = need(a, 1, "artifact (its slug)")?;
    mixtape_core::artifacts::SiteSlug::new(raw)
        .map(|s| s.to_string())
        .map_err(|e| format!("{raw:?}: {e}"))
}

fn number(raw: &str) -> Result<u32, String> {
    raw.trim_start_matches('v')
        .parse::<u32>()
        .ok()
        .filter(|n| *n > 0)
        .ok_or_else(|| format!("{raw:?} isn't a version number"))
}

fn version_flag(a: &Args) -> Result<Option<u32>, String> {
    a.value("--version").map(number).transpose()
}

// ---------------------------------------------------------------- publish

/// One file to publish: its path in the site and its bytes.
struct Local {
    path: String,
    bytes: Vec<u8>,
}

fn publish(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--slug", "--title", "--message", "--preview"])?;
    let src = PathBuf::from(need(a, 1, "folder or file to publish")?);
    let raw = a
        .value("--slug")
        .ok_or("name the artifact with --slug (lowercase letters, digits and -)")?;
    let slug = mixtape_core::artifacts::SiteSlug::new(raw)
        .map_err(|e| format!("{raw:?}: {e}"))?
        .to_string();
    let target = if a.flag("--preview") {
        "preview"
    } else {
        "live"
    };
    let message = a.value("--message").unwrap_or("Published from the CLI");
    let meta = std::fs::metadata(&src).map_err(|e| format!("{}: {e}", src.display()))?;
    let ext = src
        .extension()
        .and_then(|e| e.to_str())
        .map(str::to_ascii_lowercase);
    let published = if meta.is_file() && ext.as_deref() == Some("zip") {
        let bytes = read_capped(&src, MAX_DOWNLOAD)?;
        let mut q = format!("?message={}&target={target}", pct_encode(message));
        if let Some(t) = a.value("--title") {
            let _ = write!(q, "&title={}", pct_encode(t));
        }
        let out = io.bytes(
            "POST",
            &format!("/api/artifacts/{slug}/zip{q}"),
            Some(("application/zip", bytes)),
            1 << 20,
        )?;
        serde_json::from_slice::<Value>(&out).map_err(|e| e.to_string())?
    } else {
        let files = if meta.is_dir() {
            walk(&src)?
        } else {
            vec![single(&src, ext.as_deref())?]
        };
        upload(io, &slug, a, &files, (message, target))?
    };
    if a.json() {
        return print_json(io, &published);
    }
    let v = published["version"].as_u64().unwrap_or(0);
    let landed = text(&published, "target");
    let hub = io.hub();
    io.say(&format!(
        "Published {slug} v{v} ({landed}): {} new of {}",
        size(published["new_bytes"].as_u64().unwrap_or(0)),
        size(published["total_bytes"].as_u64().unwrap_or(0))
    ));
    io.say(&format!("Version: {hub}/a/{slug}--v{v}/"));
    if landed == "live" {
        io.say(&format!("Live: {hub}/a/{slug}/"));
    } else {
        io.say(&format!(
            "Preview: {hub}/artifacts/{slug} (promote it to make it live)"
        ));
    }
    for w in str_list(&published, "warnings") {
        io.note(&format!("note: {w}"));
    }
    Ok(ExitCode::SUCCESS)
}

/// Start (every file by hash), send what the hub lacks, finish.
fn upload(
    io: &mut dyn Io,
    slug: &str,
    a: &Args,
    files: &[Local],
    (message, target): (&str, &str),
) -> Result<Value, String> {
    if files.is_empty() {
        return Err("nothing to publish: no files".to_owned());
    }
    if files.len() > MAX_FILES_PER_VERSION {
        return Err(format!(
            "{} files; a version holds at most {MAX_FILES_PER_VERSION}",
            files.len()
        ));
    }
    let total: u64 = files.iter().map(|f| f.bytes.len() as u64).sum();
    if total > MAX_VERSION_BYTES {
        return Err(format!(
            "{} in all; a version holds at most {}",
            size(total),
            size(MAX_VERSION_BYTES)
        ));
    }
    let mut config = None;
    let mut by_id: BTreeMap<String, &Local> = BTreeMap::new();
    let mut wire = Vec::new();
    for f in files {
        if CONFIG_FILES.contains(&f.path.as_str()) {
            config = Some(
                String::from_utf8(f.bytes.clone()).map_err(|_| format!("{} isn't text", f.path))?,
            );
            continue;
        }
        let id = BlobId(Sha256::digest(&f.bytes).into()).hex();
        wire.push(json!({ "path": f.path, "sha256": id, "size": f.bytes.len() }));
        by_id.insert(id, f);
    }
    let started = io.call(
        "POST",
        &format!("/api/artifacts/{slug}/publish/start"),
        Some(&json!({
            "slug": slug,
            "title": a.value("--title"),
            "files": wire,
            "config": config,
            "message": message,
            "target": target,
        })),
    )?;
    let draft = seg(text(&started, "draft"), "draft")?;
    for id in str_list(&started, "missing") {
        let f = by_id
            .get(id)
            .ok_or_else(|| format!("the hub asked for a blob it wasn't sent: {id}"))?;
        io.bytes(
            "PUT",
            &format!("/api/artifacts/{slug}/draft/{draft}/blob/{id}"),
            Some(("application/octet-stream", f.bytes.clone())),
            1 << 20,
        )?;
    }
    for w in str_list(&started, "warnings") {
        io.note(&format!("note: {w}"));
    }
    io.call(
        "POST",
        &format!("/api/artifacts/{slug}/draft/{draft}/finish"),
        None,
    )
}

/// A single page or file. An `.html` or `.md` becomes the front page.
fn single(src: &Path, ext: Option<&str>) -> Result<Local, String> {
    let name = src
        .file_name()
        .and_then(|n| n.to_str())
        .ok_or_else(|| format!("{} has no usable name", src.display()))?;
    let path = match ext {
        Some("html" | "htm") => "index.html".to_owned(),
        Some("md" | "markdown") => "index.md".to_owned(),
        _ => name.to_owned(),
    };
    Ok(Local {
        path,
        bytes: read_capped(src, MAX_FILE_BYTES)?,
    })
}

/// Every file under `root` by its path inside it, links and [`SKIPPED`] names left out.
fn walk(root: &Path) -> Result<Vec<Local>, String> {
    let mut out = Vec::new();
    let mut stack = vec![root.to_path_buf()];
    let mut total = 0u64;
    while let Some(dir) = stack.pop() {
        let mut entries: Vec<_> = std::fs::read_dir(&dir)
            .map_err(|e| format!("{}: {e}", dir.display()))?
            .flatten()
            .collect();
        entries.sort_by_key(std::fs::DirEntry::file_name);
        for e in entries {
            let name = e.file_name();
            if SKIPPED.iter().any(|s| name == *s) {
                continue;
            }
            let p = e.path();
            let meta = std::fs::symlink_metadata(&p).map_err(|e| e.to_string())?;
            let rel = p
                .strip_prefix(root)
                .map_err(|e| e.to_string())?
                .to_str()
                .ok_or_else(|| format!("{} isn't UTF-8", p.display()))?
                .to_owned();
            if meta.file_type().is_symlink() {
                eprintln!("note: left out {rel} (a link)");
            } else if meta.is_dir() {
                stack.push(p);
            } else if meta.is_file() {
                total += meta.len();
                if total > MAX_VERSION_BYTES {
                    return Err(format!(
                        "{} holds more than {}, the most one version holds",
                        root.display(),
                        size(MAX_VERSION_BYTES)
                    ));
                }
                out.push(Local {
                    path: rel,
                    bytes: read_capped(&p, MAX_FILE_BYTES)?,
                });
            }
        }
    }
    out.sort_by(|a, b| a.path.cmp(&b.path));
    Ok(out)
}

fn read_capped(p: &Path, limit: u64) -> Result<Vec<u8>, String> {
    let len = std::fs::metadata(p)
        .map_err(|e| format!("{}: {e}", p.display()))?
        .len();
    if len > limit {
        return Err(format!(
            "{} is {}; the most is {}",
            p.display(),
            size(len),
            size(limit)
        ));
    }
    std::fs::read(p).map_err(|e| format!("{}: {e}", p.display()))
}

fn size(n: u64) -> String {
    #[allow(clippy::cast_precision_loss)]
    let f = n as f64;
    if n >= 1 << 20 {
        format!("{:.1} MiB", f / f64::from(1u32 << 20))
    } else if n >= 1 << 10 {
        format!("{:.1} KiB", f / 1024.0)
    } else {
        format!("{n} B")
    }
}

// ---------------------------------------------------------------- reads

fn list(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    list_get(
        io,
        a,
        "/api/artifacts/index",
        "artifacts",
        Some("No artifacts yet. Publish one: mxtp artifacts publish <folder> --slug <name>"),
        |r| {
            let slot = |k: &str| {
                r[k].as_u64()
                    .map_or_else(|| "-".to_owned(), |n| format!("v{n}"))
            };
            format!(
                "{}  {}  live {}  preview {}  {}",
                text(r, "slug"),
                text(r, "visibility"),
                slot("live"),
                slot("preview"),
                text(r, "title")
            )
        },
    )
}

fn show(io: &mut dyn Io, a: &Args, versions_only: bool) -> Result<ExitCode, String> {
    let slug = slug(a)?;
    get_render(io, a, &format!("/api/artifacts/{slug}"), |io, v| {
        let art = &v["artifact"];
        if !versions_only {
            let hub = io.hub();
            let slot = |k: &str| {
                art[k]
                    .as_u64()
                    .map_or_else(|| "none".to_owned(), |n| format!("v{n}"))
            };
            io.say(&format!("{slug}: {}", text(art, "title")));
            io.say(&format!(
                "Who sees it: {}; share links: {}",
                text(art, "visibility"),
                v["shares"].as_u64().unwrap_or(0)
            ));
            io.say(&format!(
                "Live: {}  Preview: {}",
                slot("live"),
                slot("preview")
            ));
            io.say(&format!("Page: {hub}/artifacts/{slug}"));
        }
        for r in arr(v, "versions") {
            let by = match &r["by"] {
                Value::String(s) => s.clone(),
                Value::Object(o) => o
                    .get("agent")
                    .and_then(|m| m.get("machine"))
                    .and_then(Value::as_str)
                    .map_or_else(|| "agent".to_owned(), |m| format!("agent on {m}")),
                _ => String::new(),
            };
            io.say(&format!(
                "v{}  {} files  {}  by {by}  {}",
                r["version"].as_u64().unwrap_or(0),
                r["files"].as_u64().unwrap_or(0),
                size(r["total_bytes"].as_u64().unwrap_or(0)),
                text(r, "message")
            ));
        }
    })
}

fn promote(io: &mut dyn Io, a: &Args, slug: &str, v: u32) -> Result<ExitCode, String> {
    let out = io.call(
        "POST",
        &format!("/api/artifacts/{slug}/promote"),
        Some(&json!({ "version": v })),
    )?;
    let hub = io.hub();
    done(
        io,
        a,
        &out,
        &format!("{slug} v{v} is live: {hub}/a/{slug}/"),
    )
}

/// Back to `version`, or the newest one before the live one.
fn rollback(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let slug = slug(a)?;
    let to = if let Some(raw) = a.word(2) {
        number(raw)?
    } else {
        let v = io.call("GET", &format!("/api/artifacts/{slug}"), None)?;
        let live = v["artifact"]["live"]
            .as_u64()
            .ok_or_else(|| format!("{slug} has no live version to roll back"))?;
        v["versions"]
            .as_array()
            .into_iter()
            .flatten()
            .filter_map(|r| r["version"].as_u64())
            .filter(|n| *n < live)
            .max()
            .and_then(|n| u32::try_from(n).ok())
            .ok_or_else(|| format!("{slug} has no version before v{live}"))?
    };
    promote(io, a, &slug, to)
}

fn export(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--version", "--out"])?;
    let slug = slug(a)?;
    let v = version_flag(a)?;
    let q = v.map_or_else(String::new, |n| format!("?v={n}"));
    let out = a.value("--out").map_or_else(
        || PathBuf::from(v.map_or_else(|| format!("{slug}.zip"), |n| format!("{slug}-v{n}.zip"))),
        PathBuf::from,
    );
    if out.exists() {
        return Err(format!("{} is already there", out.display()));
    }
    let bytes = io.bytes(
        "GET",
        &format!("/api/artifacts/{slug}/export.zip{q}"),
        None,
        MAX_DOWNLOAD,
    )?;
    std::fs::write(&out, &bytes).map_err(|e| format!("{}: {e}", out.display()))?;
    io.say(&format!(
        "Saved {} ({})",
        out.display(),
        size(bytes.len() as u64)
    ));
    Ok(ExitCode::SUCCESS)
}

/// One version's files into a new folder, each checked against its hash.
fn pull(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--version", "--out"])?;
    let slug = slug(a)?;
    let v = if let Some(n) = version_flag(a)? {
        n
    } else {
        let s = io.call("GET", &format!("/api/artifacts/{slug}"), None)?;
        let art = &s["artifact"];
        art["live"]
            .as_u64()
            .or_else(|| art["preview"].as_u64())
            .and_then(|n| u32::try_from(n).ok())
            .ok_or_else(|| format!("{slug} has no live or preview version"))?
    };
    let dir = PathBuf::from(a.value("--out").unwrap_or(&slug));
    if dir.exists() && std::fs::read_dir(&dir).map_or(true, |mut d| d.next().is_some()) {
        return Err(format!("{} is already there and not empty", dir.display()));
    }
    let m: VersionManifest =
        serde_json::from_value(io.call("GET", &format!("/api/artifacts/{slug}/v/{v}"), None)?)
            .map_err(|e| format!("the hub's manifest isn't valid: {e}"))?;
    for f in m.files.values() {
        let bytes = io.bytes(
            "GET",
            &format!("/api/artifacts/blob/{}", f.blob.hex()),
            None,
            MAX_FILE_BYTES,
        )?;
        if BlobId(Sha256::digest(&bytes).into()) != f.blob {
            return Err(format!(
                "{} came back with other bytes than its hash",
                f.path
            ));
        }
        let at = dir.join(f.path.as_str());
        if let Some(parent) = at.parent() {
            std::fs::create_dir_all(parent).map_err(|e| format!("{}: {e}", parent.display()))?;
        }
        std::fs::write(&at, &bytes).map_err(|e| format!("{}: {e}", at.display()))?;
    }
    io.say(&format!(
        "Pulled {slug} v{v} into {} ({} files)",
        dir.display(),
        m.files.len()
    ));
    Ok(ExitCode::SUCCESS)
}

fn comments(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--version", "--unresolved"])?;
    let slug = slug(a)?;
    let mut q = Vec::new();
    if let Some(v) = version_flag(a)? {
        q.push(format!("version={v}"));
    }
    if a.flag("--unresolved") {
        q.push("unresolved=true".to_owned());
    }
    let q = if q.is_empty() {
        String::new()
    } else {
        format!("?{}", q.join("&"))
    };
    list_get(
        io,
        a,
        &format!("/api/artifacts/{slug}/comments{q}"),
        "comments",
        Some("No comments."),
        |c| {
            let at = c["path"]
                .as_str()
                .map_or_else(String::new, |p| format!(" on {p}"));
            let re = c["reply_to"]
                .as_str()
                .map_or_else(String::new, |r| format!(" (reply to {r})"));
            let resolved = if is_true(c, "resolved") {
                " [resolved]"
            } else {
                ""
            };
            format!(
                "{}  v{}{at}{re}{resolved}: {}",
                text(c, "id"),
                c["version"].as_u64().unwrap_or(0),
                text(c, "body")
            )
        },
    )
}

fn reply(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--resolve"])?;
    let slug = slug(a)?;
    let id = seg(need(a, 2, "comment id")?, "comment")?;
    let body = a.words.get(3..).map_or_else(String::new, |w| w.join(" "));
    if body.trim().is_empty() && !a.flag("--resolve") {
        return Err("say the reply: mxtp artifacts reply <slug> <comment-id> <text>".to_owned());
    }
    let path = format!("/api/artifacts/{slug}/comments");
    let mut last = Value::Null;
    if !body.trim().is_empty() {
        last = io.call(
            "POST",
            &path,
            Some(&json!({ "reply_to": id, "body": body })),
        )?;
    }
    if a.flag("--resolve") {
        last = io.call(
            "POST",
            &path,
            Some(&json!({ "resolve": id, "resolved": true })),
        )?;
    }
    done(io, a, &last, &format!("Answered {id} on {slug}."))
}

// ---------------------------------------------------------------- the owner's

fn share(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--label", "--version", "--expires", "--password"])?;
    let slug = slug(a)?;
    let password = if a.flag("--password") {
        Some(io.read_secret("Password for the link (not shown): ")?)
    } else {
        None
    };
    let v = io.call(
        "POST",
        &format!("/api/admin/artifacts/{slug}/shares"),
        Some(&json!({
            "label": a.value("--label").unwrap_or(""),
            "version": version_flag(a)?,
            "expires": a.value("--expires").unwrap_or("never"),
            "password": password,
        })),
    )?;
    done(
        io,
        a,
        &v,
        &format!(
            "Share link {}: {}",
            text(&v["share"], "id"),
            text(&v, "url")
        ),
    )
}

fn shares(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    let slug = slug(a)?;
    list_get(
        io,
        a,
        &format!("/api/admin/artifacts/{slug}/shares"),
        "shares",
        Some("No share links."),
        |s| {
            let state = if is_true(s, "live") {
                "live"
            } else if is_true(s, "revoked") {
                "revoked"
            } else {
                "expired"
            };
            format!("{}  {state}  {}", text(s, "id"), text(s, "label"))
        },
    )
}

fn domains(io: &mut dyn Io, a: &Args) -> Result<ExitCode, String> {
    a.only(&["--target"])?;
    let verb = a.word(1).unwrap_or("list");
    if verb == "list" {
        return list_get(
            io,
            a,
            "/api/admin/artifacts/domains",
            "domains",
            Some("No domains."),
            |d| format!("{}  {}", text(d, "name"), d["status"]),
        );
    }
    let name = a
        .word(2)
        .ok_or_else(|| format!("name the domain: mxtp artifacts domains {verb} <name>"))?;
    let body = json!({ "name": name, "target": a.value("--target").unwrap_or("") });
    let path = match verb {
        "add" => "/api/admin/artifacts/domains",
        "check" => "/api/admin/artifacts/domains/check",
        "attach" => "/api/admin/artifacts/domains/attach",
        "remove" => "/api/admin/artifacts/domains/remove",
        other => {
            return Err(format!("unknown command: mxtp artifacts domains {other}"));
        }
    };
    let v = io.call("POST", path, Some(&body))?;
    if a.json() {
        return print_json(io, &v);
    }
    match verb {
        "add" | "check" => {
            io.say(&format!("{name}: {}", v["status"]));
            for r in arr(&v, "records") {
                io.say(&format!(
                    "  {} {} {}",
                    text(r, "type"),
                    text(r, "name"),
                    text(r, "value")
                ));
            }
        }
        "attach" => io.say(&format!("{name} now serves {}.", body["target"])),
        _ => io.say(&format!("Removed {name}.")),
    }
    Ok(ExitCode::SUCCESS)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_folder_goes_up_without_git_or_finder_litter() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path();
        for (p, b) in [
            ("index.html", "<h1>hi</h1>"),
            ("css/site.css", "h1{}"),
            (".git/config", "x"),
            ("img/.DS_Store", "x"),
            ("__MACOSX/a", "x"),
        ] {
            let at = root.join(p);
            std::fs::create_dir_all(at.parent().unwrap()).unwrap();
            std::fs::write(at, b).unwrap();
        }
        std::os::unix::fs::symlink("/etc/hostname", root.join("link.txt")).unwrap();
        let got: Vec<String> = walk(root).unwrap().into_iter().map(|f| f.path).collect();
        assert_eq!(got, ["css/site.css", "index.html"]);
    }

    #[test]
    fn a_single_page_becomes_the_front_page() {
        let tmp = tempfile::tempdir().unwrap();
        for (name, ext, want) in [
            ("report.html", "html", "index.html"),
            ("notes.md", "md", "index.md"),
            ("chart.svg", "svg", "chart.svg"),
        ] {
            let p = tmp.path().join(name);
            std::fs::write(&p, "x").unwrap();
            assert_eq!(single(&p, Some(ext)).unwrap().path, want);
        }
        assert_eq!(pct_encode("a b&c/é"), "a%20b%26c%2F%C3%A9");
        assert_eq!(number("v3").unwrap(), 3);
        assert!(number("0").is_err());
    }

    struct FakeIo {
        calls: Vec<(String, String)>,
        lines: Vec<String>,
    }

    impl Io for FakeIo {
        fn hub(&self) -> String {
            "https://hub.example".to_owned()
        }
        fn call(
            &mut self,
            method: &str,
            path: &str,
            _body: Option<&Value>,
        ) -> Result<Value, String> {
            self.calls.push((method.to_owned(), path.to_owned()));
            if path.ends_with("/publish/start") {
                Ok(json!({ "draft": "d1", "missing": [], "warnings": [] }))
            } else {
                Ok(
                    json!({ "version": 1, "target": "live", "new_bytes": 12, "total_bytes": 12, "warnings": [] }),
                )
            }
        }
        fn bytes(
            &mut self,
            method: &str,
            path: &str,
            _body: Option<(&str, Vec<u8>)>,
            _limit: u64,
        ) -> Result<Vec<u8>, String> {
            self.calls.push((method.to_owned(), path.to_owned()));
            Ok(Vec::new())
        }
        fn say(&mut self, line: &str) {
            self.lines.push(line.to_owned());
        }
        fn note(&mut self, line: &str) {
            self.lines.push(line.to_owned());
        }
        fn read_text(&mut self, _path: &str) -> Result<String, String> {
            Ok(String::new())
        }
        fn read_skill(&mut self, _path: &str) -> Result<(String, Vec<(String, String)>), String> {
            Ok((String::new(), Vec::new()))
        }
        fn exists(&self, _path: &str) -> bool {
            false
        }
        fn read_secret(&mut self, _prompt: &str) -> Result<String, String> {
            Ok(String::new())
        }
    }

    #[test]
    fn artifacts_import_is_an_alias_for_publish() {
        let tmp = tempfile::tempdir().unwrap();
        let html = tmp.path().join("report.html");
        std::fs::write(&html, "<h1>Hello</h1>").unwrap();
        let html_str = html.to_str().unwrap();
        let args =
            Args::parse(&["import", html_str, "--slug", "q3-report", "--title", "Q3"]).unwrap();
        let mut io = FakeIo {
            calls: Vec::new(),
            lines: Vec::new(),
        };
        let code = run(&mut io, &args).unwrap();
        assert_eq!(code, ExitCode::SUCCESS);
        assert_eq!(
            io.calls,
            vec![
                (
                    "POST".to_owned(),
                    "/api/artifacts/q3-report/publish/start".to_owned()
                ),
                (
                    "POST".to_owned(),
                    "/api/artifacts/q3-report/draft/d1/finish".to_owned()
                ),
            ]
        );
        assert!(
            io.lines
                .iter()
                .any(|l| l.contains("Published q3-report v1"))
        );
    }
}
