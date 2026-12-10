//! Artifacts tools for the built-in Mixtape MCP server (decision 0111), as an agent on the
//! machine whose gateway token called ([`Publisher::Agent`]).
//!
//! An agent may list and read artifacts, publish a version with its files inline, promote a
//! private artifact nobody else sees, and read and answer comments. Every change goes
//! through the store, which applies [`policy::may`]: an agent's publish to an artifact
//! others can see (public, or with a live share link) always lands in preview, and no tool
//! here changes visibility, share links or domains, or deletes anything. While Artifacts is
//! off the tools aren't listed and every call answers "artifacts off".

use std::collections::BTreeMap;
use std::io::Read as _;
use std::sync::Arc;

use base64::Engine as _;
use mixtape_core::artifacts::policy::{self, Action, Effective};
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::wire::{
    ArtifactSummary, NewComment, PublishFinish, PublishStart, WireFile,
};
use mixtape_core::artifacts::{
    Artifact, CONFIG_FILES, FilePath, Publisher, SiteSlug, Target, VersionManifest, VersionNo,
    limits, mime,
};
use serde::Deserialize;
use serde_json::{Value, json};

use super::ToolOutcome;
use crate::AppState;
use crate::artifacts::{Runtime, active, blocking};
use crate::clients::now;

/// The most of one file `read_artifact_file` answers.
const MAX_READ_BYTES: u64 = 1 << 20;
/// Versions `read_artifact` lists, newest first.
const VERSIONS_SHOWN: u32 = 20;

/// Why a call was refused, in the use log's words (never the arguments).
fn refused(e: &StoreError) -> &'static str {
    match e {
        StoreError::NotFound => "not found",
        StoreError::Refused(_) => "refused",
        StoreError::Invalid(_) => "invalid input",
        StoreError::Secret { .. } => "secret detected",
        StoreError::Quota { .. } => "quota",
        StoreError::Conflict(_) => "conflict",
        StoreError::Io(_) => "store failed",
    }
}

fn store_err(e: &StoreError) -> ToolOutcome {
    if let StoreError::Io(m) = e {
        tracing::error!("artifact store: {m}");
        return ToolOutcome::err(
            "store failed",
            "The artifact store failed; nothing changed.",
        );
    }
    ToolOutcome::err(refused(e), e.to_string())
}

/// What every tool shares: the store while Artifacts is on, the caller, the runtime.
struct Ctx {
    st: Arc<dyn ArtifactStore>,
    rt: Arc<Runtime>,
    by: Publisher,
    hub: String,
}

fn ctx(s: &AppState, machine: &str) -> Result<Ctx, ToolOutcome> {
    let Some(st) = active(s) else {
        return Err(ToolOutcome::err(
            "artifacts off",
            "Artifacts is off on this hub; the owner can turn it on in Settings.",
        ));
    };
    Ok(Ctx {
        st,
        rt: Arc::clone(&s.artifact_rt),
        by: Publisher::Agent {
            machine: machine.to_owned(),
        },
        hub: s
            .writer
            .as_ref()
            .map_or_else(String::new, |w| w.origin().to_owned()),
    })
}

fn args<T: for<'de> Deserialize<'de>>(v: Value) -> Result<T, ToolOutcome> {
    serde_json::from_value(v)
        .map_err(|e| ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")))
}

/// Runs `f` off the async threads with the context; a store refusal becomes the tool's.
async fn run(
    s: &AppState,
    machine: &str,
    f: impl FnOnce(&Ctx) -> Result<Value, StoreError> + Send + 'static,
) -> ToolOutcome {
    let c = match ctx(s, machine) {
        Ok(c) => c,
        Err(o) => return o,
    };
    match blocking(move || f(&c)).await {
        Ok(v) => ToolOutcome::ok(v),
        Err(e) => store_err(&e),
    }
}

fn slug(raw: &str) -> Result<SiteSlug, StoreError> {
    SiteSlug::new(raw.trim()).map_err(|e| StoreError::Invalid(e.0))
}

/// The artifact `by` may read: there, and not deleted.
fn readable(c: &Ctx, slug: &SiteSlug) -> Result<Artifact, StoreError> {
    let a = c.st.get(slug)?;
    policy::may(&c.by, Action::Read, a.as_ref(), 0)?;
    a.ok_or(StoreError::NotFound)
}

fn live_shares(c: &Ctx, slug: &SiteSlug) -> Result<usize, StoreError> {
    let t = now();
    Ok(c.st.shares(slug)?.iter().filter(|l| l.live(t)).count())
}

/// `version`, else live, else preview, else the newest.
fn pick(a: &Artifact, version: Option<u32>) -> Result<VersionNo, StoreError> {
    match version {
        Some(n) => VersionNo::new(n)
            .filter(|v| v.get() <= a.latest)
            .ok_or_else(|| StoreError::Invalid(format!("There is no version {n}."))),
        None => a
            .live
            .or(a.preview)
            .or_else(|| VersionNo::new(a.latest))
            .ok_or_else(|| StoreError::Invalid("This artifact has no version yet.".into())),
    }
}

fn manifest(c: &Ctx, slug: &SiteSlug, v: VersionNo) -> Result<Arc<VersionManifest>, StoreError> {
    c.rt.manifests
        .get(c.st.as_ref(), slug, v)?
        .ok_or_else(|| StoreError::Invalid(format!("There is no version {v}.")))
}

/// Where to see an artifact in the hub, and where paired machines keep a read-only copy.
fn links(c: &Ctx, slug: &SiteSlug, version: Option<VersionNo>) -> Value {
    let hub = &c.hub;
    let mut out = json!({
        "page": format!("{hub}/artifacts/{slug}"),
        "live": format!("{hub}/a/{slug}/"),
        "mirror": format!("~/.local/share/mixtape/artifacts/{slug}/live"),
        "mirror_preview": format!("~/.local/share/mixtape/artifacts/{slug}/preview"),
    });
    if let Some(v) = version {
        out["version"] = json!(format!("{hub}/a/{slug}--v{v}/"));
    }
    out
}

// ---------------------------------------------------------------- reads

pub(crate) async fn list_artifacts(s: &AppState, machine: &str) -> ToolOutcome {
    run(s, machine, |c| {
        let mut rows = Vec::new();
        for a in c.st.list(false)? {
            let shares = live_shares(c, &a.slug)?;
            let mut row = serde_json::to_value(ArtifactSummary::of(&a, shares))
                .map_err(|e| StoreError::Io(e.to_string()))?;
            row["links"] = links(c, &a.slug, None);
            rows.push(row);
        }
        Ok(json!({ "count": rows.len(), "artifacts": rows }))
    })
    .await
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReadArgs {
    slug: String,
    #[serde(default)]
    version: Option<u32>,
}

pub(crate) async fn read_artifact(s: &AppState, machine: &str, raw: Value) -> ToolOutcome {
    let want: ReadArgs = match args(raw) {
        Ok(w) => w,
        Err(o) => return o,
    };
    run(s, machine, move |c| {
        let slug = slug(&want.slug)?;
        let art = readable(c, &slug)?;
        let v = pick(&art, want.version)?;
        let m = manifest(c, &slug, v)?;
        let mut versions = Vec::new();
        for n in (1..=art.latest).rev().take(VERSIONS_SHOWN as usize) {
            let Some(n) = VersionNo::new(n) else { continue };
            if let Some(vm) = c.rt.manifests.get(c.st.as_ref(), &slug, n)? {
                versions.push(json!({
                    "version": n,
                    "message": vm.message,
                    "by": vm.by,
                    "at": vm.at,
                    "files": vm.files.len(),
                    "total_bytes": vm.total_bytes,
                }));
            }
        }
        let files: Vec<Value> = m
            .files
            .values()
            .map(|f| json!({ "path": f.path, "size": f.size, "mime": f.mime }))
            .collect();
        Ok(json!({
            "artifact": art,
            "shares": live_shares(c, &slug)?,
            "versions": versions,
            "version": v,
            "message": m.message,
            "files": files,
            "links": links(c, &slug, Some(v)),
        }))
    })
    .await
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReadFileArgs {
    slug: String,
    #[serde(default)]
    version: Option<u32>,
    path: String,
}

pub(crate) async fn read_artifact_file(s: &AppState, machine: &str, raw: Value) -> ToolOutcome {
    let want: ReadFileArgs = match args(raw) {
        Ok(w) => w,
        Err(o) => return o,
    };
    run(s, machine, move |c| {
        let slug = slug(&want.slug)?;
        let art = readable(c, &slug)?;
        let v = pick(&art, want.version)?;
        let m = manifest(c, &slug, v)?;
        let path = FilePath::new(want.path.trim().trim_start_matches('/'))
            .map_err(|e| StoreError::Invalid(e.0))?;
        let f = m
            .files
            .get(&path)
            .ok_or_else(|| StoreError::Invalid(format!("Version {v} has no {path}.")))?;
        if !mime::is_text(&f.mime) {
            return Err(StoreError::Invalid(format!(
                "{path} isn't text ({}); open it in the hub instead.",
                f.mime
            )));
        }
        if f.size > MAX_READ_BYTES {
            return Err(StoreError::Invalid(format!(
                "{path} is over 1 MiB; open it in the hub instead."
            )));
        }
        let mut bytes = Vec::new();
        c.st.open_blob(&f.blob)?
            .take(MAX_READ_BYTES)
            .read_to_end(&mut bytes)?;
        let text = String::from_utf8(bytes)
            .map_err(|_| StoreError::Invalid(format!("{path} isn't UTF-8 text.")))?;
        Ok(json!({
            "slug": slug,
            "version": v,
            "path": path,
            "mime": f.mime,
            "content": text,
        }))
    })
    .await
}

// ---------------------------------------------------------------- publish and promote

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct InlineFile {
    path: String,
    content: String,
    #[serde(default)]
    encoding: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PublishArgs {
    slug: String,
    #[serde(default)]
    title: Option<String>,
    #[serde(default)]
    message: Option<String>,
    files: Vec<InlineFile>,
    #[serde(default)]
    base_version: Option<u32>,
    #[serde(default)]
    delete_paths: Vec<String>,
    #[serde(default)]
    target: Option<Target>,
}

/// An inline file's bytes.
fn decode(f: &InlineFile) -> Result<Vec<u8>, StoreError> {
    match f.encoding.as_deref().unwrap_or("utf8") {
        "utf8" | "utf-8" | "text" => Ok(f.content.clone().into_bytes()),
        "base64" => base64::engine::general_purpose::STANDARD
            .decode(f.content.trim())
            .map_err(|_| StoreError::Invalid(format!("{} isn't valid base64.", f.path))),
        other => Err(StoreError::Invalid(format!(
            "{other:?} isn't an encoding; use utf8 or base64."
        ))),
    }
}

/// Refuses text holding a secret before any of it is stored (the store scans again at
/// finish, for every actor).
fn no_secret(path: &str, bytes: &[u8]) -> Result<(), StoreError> {
    if !mime::is_text(mime::for_path(path)) {
        return Ok(());
    }
    let Ok(text) = std::str::from_utf8(bytes) else {
        return Ok(());
    };
    match mixtape_core::catalog::secret::secret_line(text) {
        Some(line) => Err(StoreError::Secret {
            path: path.to_owned(),
            line,
        }),
        None => Ok(()),
    }
}

/// Every inline file's path and bytes, decoded first: nothing is stored unless the whole
/// publish fits and holds no secret.
fn decode_all(files: &[InlineFile]) -> Result<Vec<(String, Vec<u8>)>, StoreError> {
    let mut decoded = Vec::with_capacity(files.len());
    let mut total = 0u64;
    for f in files {
        let bytes = decode(f)?;
        total = total.saturating_add(bytes.len() as u64);
        if total > limits::MAX_INLINE_MCP_BYTES {
            return Err(StoreError::Invalid(format!(
                "A publish through MCP carries at most {} MiB inline; use `mxtp artifacts publish <folder>` for more.",
                limits::MAX_INLINE_MCP_BYTES >> 20
            )));
        }
        let path = f.path.trim().trim_start_matches('/').to_owned();
        if !CONFIG_FILES.contains(&path.as_str()) {
            FilePath::new(&path).map_err(|e| StoreError::Invalid(e.0))?;
        }
        no_secret(&path, &bytes)?;
        decoded.push((path, bytes));
    }
    Ok(decoded)
}

/// The base version's files (less `delete`) and config text, or nothing without a base.
fn base_files(
    c: &Ctx,
    slug: &SiteSlug,
    existing: Option<&Artifact>,
    base: Option<u32>,
    delete: &[String],
) -> Result<(BTreeMap<String, WireFile>, Option<String>), StoreError> {
    let mut files = BTreeMap::new();
    let Some(n) = base else {
        if !delete.is_empty() {
            return Err(StoreError::Invalid(
                "delete_paths needs a base_version to delete from.".into(),
            ));
        }
        return Ok((files, None));
    };
    let art =
        existing.ok_or_else(|| StoreError::Invalid("There is no base version yet.".into()))?;
    let m = manifest(c, slug, pick(art, Some(n))?)?;
    for (p, f) in &m.files {
        files.insert(
            p.to_string(),
            WireFile {
                path: p.to_string(),
                sha256: f.blob,
                size: f.size,
            },
        );
    }
    for d in delete {
        let d = d.trim().trim_start_matches('/');
        if files.remove(d).is_none() {
            return Err(StoreError::Invalid(format!("Version {n} has no {d}.")));
        }
    }
    Ok((files, mixtape_fs::artifacts::config_json(&m.config)))
}

#[allow(clippy::needless_pass_by_value)] // moved into the blocking call
fn publish(c: &Ctx, a: PublishArgs) -> Result<Value, StoreError> {
    let slug = slug(&a.slug)?;
    let asked = a.target.unwrap_or_default();
    let existing = c.st.get(&slug)?;
    // Refused before a byte is stored: a deleted artifact, or anything else the policy says.
    policy::may(
        &c.by,
        Action::Publish(asked),
        existing.as_ref(),
        live_shares(c, &slug)?,
    )?;
    if a.files.is_empty() && a.base_version.is_none() {
        return Err(StoreError::Invalid(
            "A version needs at least one file.".into(),
        ));
    }
    let decoded = decode_all(&a.files)?;
    let (mut files, mut config) =
        base_files(c, &slug, existing.as_ref(), a.base_version, &a.delete_paths)?;
    for (path, bytes) in decoded {
        if CONFIG_FILES.contains(&path.as_str()) {
            config = Some(
                String::from_utf8(bytes)
                    .map_err(|_| StoreError::Invalid(format!("{path} isn't UTF-8 text.")))?,
            );
            continue;
        }
        let size = bytes.len() as u64;
        let id =
            c.st.put_blob(&c.by, None, limits::MAX_FILE_BYTES, &mut &bytes[..])?;
        files.insert(
            path.clone(),
            WireFile {
                path,
                sha256: id,
                size,
            },
        );
    }
    let started = c.st.start(
        &c.by,
        PublishStart {
            slug: slug.to_string(),
            title: a.title,
            description: None,
            files: files.into_values().collect(),
            config,
            message: a.message,
            target: asked,
        },
    )?;
    if !started.missing.is_empty() {
        return Err(StoreError::Invalid(
            "Some of the base version's files aren't in the store any more; publish them again."
                .into(),
        ));
    }
    let mut p = c.st.finish(
        &c.by,
        PublishFinish {
            draft: started.draft,
        },
    )?;
    let mut warnings = started.warnings;
    warnings.append(&mut p.warnings);
    let note = (p.target != asked).then_some(
        "Others can see this artifact, so the version landed in preview; the owner promotes it in the hub.",
    );
    Ok(json!({
        "slug": p.slug,
        "version": p.version,
        "target": p.target,
        "total_bytes": p.total_bytes,
        "new_bytes": p.new_bytes,
        "warnings": warnings,
        "note": note,
        "links": links(c, &slug, Some(p.version)),
        "tell_the_user": format!(
            "Give the user the hub link {}/a/{}--v{}/, not a file path.",
            c.hub, p.slug, p.version
        ),
    }))
}

pub(crate) async fn publish_artifact(s: &AppState, machine: &str, raw: Value) -> ToolOutcome {
    let a: PublishArgs = match args(raw) {
        Ok(a) => a,
        Err(o) => return o,
    };
    run(s, machine, move |c| publish(c, a)).await
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PromoteArgs {
    slug: String,
    version: u32,
}

pub(crate) async fn promote_artifact(s: &AppState, machine: &str, raw: Value) -> ToolOutcome {
    let a: PromoteArgs = match args(raw) {
        Ok(a) => a,
        Err(o) => return o,
    };
    run(s, machine, move |c| {
        let slug = slug(&a.slug)?;
        let v = VersionNo::new(a.version)
            .ok_or_else(|| StoreError::Invalid("There is no version 0.".into()))?;
        let art = c.st.promote(&c.by, &slug, v)?;
        Ok(json!({ "artifact": art, "links": links(c, &slug, Some(v)) }))
    })
    .await
}

// ---------------------------------------------------------------- comments

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct CommentsArgs {
    slug: String,
    #[serde(default)]
    version: Option<u32>,
    #[serde(default)]
    unresolved_only: bool,
}

pub(crate) async fn list_artifact_comments(s: &AppState, machine: &str, raw: Value) -> ToolOutcome {
    let a: CommentsArgs = match args(raw) {
        Ok(a) => a,
        Err(o) => return o,
    };
    run(s, machine, move |c| {
        let slug = slug(&a.slug)?;
        readable(c, &slug)?;
        let list: Vec<_> =
            c.st.comments(&slug)?
                .into_iter()
                .filter(|x| a.version.is_none_or(|v| x.version.get() == v))
                .filter(|x| !a.unresolved_only || !x.resolved)
                .collect();
        Ok(json!({ "count": list.len(), "comments": list }))
    })
    .await
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReplyArgs {
    slug: String,
    comment_id: String,
    body: String,
    #[serde(default)]
    resolve: bool,
}

pub(crate) async fn reply_artifact_comment(s: &AppState, machine: &str, raw: Value) -> ToolOutcome {
    let a: ReplyArgs = match args(raw) {
        Ok(a) => a,
        Err(o) => return o,
    };
    run(s, machine, move |c| {
        let slug = slug(&a.slug)?;
        let art = readable(c, &slug)?;
        if a.resolve {
            // Asked first, so a refused resolve leaves no reply behind either.
            let allowed = policy::may(
                &c.by,
                Action::ResolveComment,
                Some(&art),
                live_shares(c, &slug)?,
            )?;
            debug_assert_eq!(allowed, Effective::Allowed);
        }
        let parent =
            c.st.comments(&slug)?
                .into_iter()
                .find(|x| x.id == a.comment_id)
                .ok_or_else(|| StoreError::Invalid("That comment isn't there any more.".into()))?;
        let reply = c.st.add_comment(
            &c.by,
            &slug,
            NewComment {
                version: parent.version,
                path: parent.path.map(|p| p.to_string()),
                body: a.body,
                reply_to: Some(parent.id.clone()),
            },
        )?;
        if a.resolve {
            c.st.resolve_comment(&c.by, &slug, &parent.id, true)?;
        }
        Ok(json!({ "reply": reply, "resolved": a.resolve }))
    })
    .await
}
