//! Owner-signed update flow: preparing pending manifests, checking `mcp.toml` for leaked
//! keys, building WebAuthn signing options (`/send/start`), verifying passkey assertions,
//! pushing the exact pinned commit, and storing verified releases (`/send/finish`).

use std::sync::Arc;

use axum::Json;
use axum::extract::State;
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Response};
use mixtape_core::release::{Manifest, OwnerKey, Signature, SignedRelease, SourceId};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use super::trust::{
    TrustedHistory, credential_in, same_key_identity, signing_keys_from, trusted_history,
    trusted_signing_keys,
};
use super::{decode_manifest, rp_id};
use crate::change::Owner;
use crate::edit::{Writer, forbidden};
use crate::{AppError, AppState, auth, release};

/// How long a built update waits for its signature.
const PENDING_TTL: std::time::Duration = std::time::Duration::from_mins(10);

/// Updates one session may have waiting at once.
const PENDING_PER_SESSION: usize = 4;

/// An update built for the owner, waiting for the passkey tap. Its manifest bytes are
/// fixed when it's built: the check page shows what they pin and the tap signs them, so
/// nothing committed afterwards can slip in.
#[derive(Debug, Clone)]
pub struct Pending {
    pub number: u64,
    pub bytes: Vec<u8>,
    pub digest: [u8; 32],
    /// The CSRF token of the session that built it: only that session may sign it.
    session: String,
    /// What it changes, read from exactly the commits it pins.
    pub(crate) review: crate::review::Review,
    /// Whether its check page was served (needed before signing when it has hooks).
    pub(super) shown: bool,
    /// Where to go once sent, and on "Not now".
    pub(super) next: String,
    pub(super) back: String,
    pub(super) expires: std::time::Instant,
}

impl Pending {
    pub(super) fn usable_by(&self, session: &str) -> bool {
        self.expires > std::time::Instant::now() && auth::same_secret(&self.session, session)
    }
}

/// Keeps `p` under a fresh id; returns the id.
fn keep(w: &Writer, p: Pending) -> String {
    let id = auth::token();
    if let Ok(mut map) = w.pending.lock() {
        let now = std::time::Instant::now();
        map.retain(|_, q| q.expires > now);
        let mine: Vec<(String, std::time::Instant)> = map
            .iter()
            .filter(|(_, q)| auth::same_secret(&q.session, &p.session))
            .map(|(k, q)| (k.clone(), q.expires))
            .collect();
        if mine.len() >= PENDING_PER_SESSION
            && let Some((oldest, _)) = mine.iter().min_by_key(|(_, e)| *e)
        {
            map.remove(oldest);
        }
        map.insert(id.clone(), p);
    }
    id
}

#[derive(Serialize)]
struct SignOptions {
    challenge: String,
    #[serde(rename = "rpId")]
    rp_id: String,
    #[serde(rename = "allowCredentials")]
    allow: Vec<AllowedKey>,
    #[serde(rename = "userVerification")]
    user_verification: &'static str,
    timeout: u32,
    /// The update being signed; `/send/finish` names it.
    pending: String,
    /// What this update carries, such as "Update 4 · Knowledge".
    summary: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    note: Option<String>,
    /// Set when newly enrolled passkeys are excluded from `allow` until paired machines
    /// receive an update signed by an already-trusted passkey.
    #[serde(rename = "passkeyNote", skip_serializing_if = "Option::is_none")]
    passkey_note: Option<String>,
}

#[derive(Serialize)]
struct AllowedKey {
    id: String,
    #[serde(rename = "type")]
    kind: &'static str,
}

/// What Send says when the machines already have everything.
pub(crate) const NOTHING_NEW: &str = "Your machines already have everything.";

#[derive(Serialize)]
struct NothingToSend {
    nothing: bool,
    /// [`NOTHING_NEW`], for the page to show in place.
    message: &'static str,
    next: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    note: Option<String>,
}

/// The update has hooks to look at first: the page to show.
#[derive(Serialize)]
struct LookFirst {
    review: String,
}

#[derive(Deserialize)]
pub struct SendStart {
    /// Where to go once sent.
    #[serde(default)]
    next: String,
    /// Where "Not now" goes.
    #[serde(default)]
    back: String,
    /// An update already built (and shown); sign exactly that one.
    #[serde(default)]
    pending: String,
}

pub(super) fn next_or_settings(next: &str) -> String {
    if next.is_empty() {
        "/settings#updates".to_owned()
    } else {
        auth::safe_next(next)
    }
}

/// Why an update isn't pushed or sent while mcp.toml holds a key.
pub(crate) const MCP_KEY: &str = "mcp.toml holds what looks like a key or token, so Mixtape won't push or send it. Set it as a key on the MCP page instead, name it in mcp.toml as {secret:<name>}, commit, then send again.";

/// An earlier commit not yet pushed holds a key in `mcp.toml`, though the latest doesn't.
const MCP_KEY_EARLIER: &str = "An unpushed commit has what looks like a key or token in mcp.toml, so Mixtape won't push or send. Rewrite that commit so it never held the key (for example, squash it into the one that took it out), then send again.";

/// Why the history couldn't be checked for keys.
fn keys_unreadable(e: &str) -> String {
    format!(
        "Mixtape couldn't read Knowledge's history to check mcp.toml for keys ({e}), so it won't push or send."
    )
}

/// Checks `mcp.toml` in `tip` and every commit pushing it would carry (`info` is what was
/// read of `repo`): nothing leaves the hub with a key in it, whoever wrote it (Mixtape or
/// an agent). Refuses when the history can't be read.
fn check_mcp_keys(
    repo: &mixtape_git::Repo,
    info: &mixtape_git::RemoteInfo,
    tip: &str,
) -> Result<(), String> {
    let commits = if info.url.is_some() {
        repo.unpushed_touching_with(info, tip, mixtape_core::catalog::MCP_FILE)
            .map_err(|e| keys_unreadable(&e.to_string()))?
    } else {
        Vec::new()
    };
    for commit in std::iter::once(tip).chain(commits.iter().map(String::as_str)) {
        let bytes = repo
            .file_at(commit, mixtape_core::catalog::MCP_FILE, u64::MAX)
            .map_err(|e| keys_unreadable(&e.to_string()))?;
        if bytes.is_some_and(|b| mixtape_fs::mcp::holds_key(&String::from_utf8_lossy(&b))) {
            return Err(if commit == tip {
                MCP_KEY.to_owned()
            } else {
                MCP_KEY_EARLIER.to_owned()
            });
        }
    }
    Ok(())
}

/// [`check_mcp_keys`] at Knowledge's HEAD, from the sources read for an update.
pub(super) fn check_knowledge_keys(read: &[release::SourceRepo]) -> Result<(), String> {
    let knowledge = read.iter().find(|r| r.id == SourceId::Knowledge);
    let (repo, info) = match knowledge.map(|k| (&k.repo, &k.info)) {
        Some((Ok(repo), Ok(info))) => (repo, info),
        Some((Err(e), _) | (_, Err(e))) => return Err(keys_unreadable(e)),
        None => return Err(keys_unreadable("not found")),
    };
    let (head, _) = info
        .head
        .as_ref()
        .ok_or_else(|| keys_unreadable("no commits yet"))?;
    check_mcp_keys(repo, info, head)
}

/// The handle the review reads each source through: the one already read for this update
/// (and its object session), or a new one for any other folder.
fn reader<'a>(
    sources: &'a mixtape_fs::Sources,
    read: &'a [release::SourceRepo],
) -> impl Fn(&std::path::Path) -> Option<mixtape_git::Repo> + 'a {
    move |root| {
        let id = if root == sources.knowledge {
            Some(SourceId::Knowledge)
        } else if sources.public_skills.as_deref() == Some(root) {
            Some(SourceId::PublicSkills)
        } else {
            None
        };
        match id.and_then(|id| read.iter().find(|r| r.id == id)) {
            Some(r) => r.repo.as_ref().ok().cloned(),
            None => mixtape_git::Repo::open(root).ok().map(|r| r.with_objects()),
        }
    }
}

/// Builds the next update and reads what it changes from the commits it pins, without
/// pushing anything to a git remote: nothing leaves the hub before the passkey tap.
/// Returns the manifest, review and notes for the owner, such as public skills waiting
/// for a push.
fn prepare(
    writer: &Writer,
    sources: &mixtape_fs::Sources,
    previous: Option<&Manifest>,
    number: u64,
    origin: &str,
    keys: Vec<OwnerKey>,
) -> Result<(Manifest, crate::review::Review, Vec<String>), String> {
    let _guard = writer
        .git
        .lock()
        .map_err(|_| "Another save is stuck.".to_owned())?;
    let open = |root: &std::path::Path| writer.repo(root);
    let read = release::read_sources(sources, &open);
    check_knowledge_keys(&read)?;
    let mut notes = Vec::new();
    let public_unpushed = read.iter().any(|r| {
        r.id == SourceId::PublicSkills
            && r.read()
                .is_some_and(|(_, info)| info.url.is_some() && info.ahead.unwrap_or(0) > 0)
    });
    if public_unpushed {
        notes.push("Public skills reach your machines after you push them.".to_owned());
    }
    let (mut manifest, skipped) = release::build_from(
        &read,
        sources,
        &open,
        number,
        origin,
        keys,
        crate::clients::now(),
    )?;
    manifest.delegations_not_before = [
        writer.delegation.revoked_before(),
        previous.and_then(|p| p.delegations_not_before),
    ]
    .into_iter()
    .flatten()
    .max();
    // Only an update the owner's passkey signs names new mxtp builds; the check page
    // lists any that change (decision "Signed self-updating mxtp").
    manifest.client_builds = release::client_builds(&writer.state_dir.join("dist"));
    notes.extend(
        skipped
            .iter()
            .map(|k| format!("{} {}.", k.source, k.reason)),
    );
    let review = crate::review::review_with(sources, previous, &manifest, &reader(sources, &read));
    Ok((manifest, review, notes))
}

/// What building an update came to.
pub(super) enum Built {
    /// The machines already have all of it.
    Nothing(Option<String>),
    /// Kept under this id.
    Kept {
        id: String,
        look: bool,
        note: Option<String>,
        previous: Option<Box<Manifest>>,
        history: TrustedHistory,
    },
}

/// Builds the next update from the commits machines can fetch now and keeps it, bytes
/// fixed, for this session to sign.
pub(super) async fn build_pending(
    s: &AppState,
    w: &Arc<Writer>,
    session: String,
    next: String,
    back: String,
) -> Result<Built, AppError> {
    let keys = w.signer.owner_keys();
    if keys.is_empty() {
        return Err(AppError::Bad(
            "Add a passkey that can sign (ES256 or Ed25519) first.".into(),
        ));
    }
    let sources = Arc::clone(&s.sources);
    let origin = w.origin().to_owned();
    let writer = Arc::clone(w);
    let keys_for_prepare = keys.clone();
    let (latest, previous, history, number, built) = tokio::task::spawn_blocking(move || {
        let latest = writer.releases.latest();
        let previous = latest.as_ref().and_then(decode_manifest);
        let history = trusted_history(&writer.releases);
        let number = writer.releases.numbers().last().map_or(1, |n| n + 1);
        let built = prepare(
            &writer,
            &sources,
            previous.as_ref(),
            number,
            &origin,
            keys_for_prepare,
        );
        (latest, previous, history, number, built)
    })
    .await
    .map_err(|_| AppError::Internal)?;
    s.invalidate().await;
    let has_trusted_key = history.owner_keys.as_ref().is_some_and(|t| {
        keys.iter()
            .any(|k| t.iter().any(|u| same_key_identity(k, u)))
    });
    // A machine takes an update signed by background sync's delegation only when it holds
    // everything before it, so one that missed an owner-signed change (or was paired since)
    // refuses it and waits for the passkey. Send also signs again when the latest
    // owner-signed update used a key machines didn't trust yet, so an already-trusted key
    // can recover them without needing an artificial commit.
    let latest_by_owner = latest.as_ref().is_some_and(|r| r.signature.is_some())
        && (history.latest_owner_trusted || !has_trusted_key);
    let (manifest, review, notes) = built.map_err(AppError::Bad)?;
    let note = (!notes.is_empty()).then(|| notes.join(" "));
    if manifest.sources.is_empty() {
        return Err(AppError::Bad(format!(
            "Nothing can reach your machines yet. {}",
            note.unwrap_or_default()
        )));
    }
    // The update also names each project and its remote (decision 0027), so a change
    // there alone is worth sending.
    if latest_by_owner
        && previous.as_ref().is_some_and(|p| {
            p.sources == manifest.sources
                && p.owner_keys == manifest.owner_keys
                && p.projects == manifest.projects
                && p.delegations_not_before == manifest.delegations_not_before
                && p.client_builds == manifest.client_builds
        })
    {
        return Ok(Built::Nothing(note));
    }
    let bytes = serde_json::to_vec(&manifest).map_err(|_| AppError::Internal)?;
    let digest: [u8; 32] = Sha256::digest(&bytes).into();
    let look = review.needs_look();
    let id = keep(
        w,
        Pending {
            number,
            bytes,
            digest,
            session,
            review,
            shown: false,
            next,
            back,
            expires: std::time::Instant::now() + PENDING_TTL,
        },
    );
    Ok(Built::Kept {
        id,
        look,
        note,
        previous: previous.map(Box::new),
        history,
    })
}

pub(super) fn review_href(id: &str) -> String {
    format!("/send/review/{id}")
}

fn build_sign_options(
    w: &Writer,
    id: String,
    p: &Pending,
    previous: Option<&Manifest>,
    history: &TrustedHistory,
    note: Option<String>,
) -> Result<SignOptions, AppError> {
    let manifest: Manifest = serde_json::from_slice(&p.bytes).map_err(|_| AppError::Internal)?;
    let changed: Vec<String> = manifest
        .sources
        .iter()
        .filter(|src| previous.and_then(|q| q.source(&src.id)) != Some(*src))
        .map(|src| release::label(&src.id))
        .collect();
    // What the tap signs, in things the owner can check: "Update 4 · 1 note changed".
    let summary = match p.review.changed.summary() {
        Some(counts) => format!("Update {} · {counts}", p.number),
        None if changed.is_empty() => format!("Update {} · passkeys", p.number),
        None => format!("Update {} · {}", p.number, changed.join(", ")),
    };
    let signing = signing_keys_from(w.signer.owner_keys(), history);
    let passkey_note = signing.exclusion_note();
    let note = match (note, passkey_note.as_ref()) {
        (Some(a), Some(b)) => Some(format!("{a} {b}")),
        (Some(a), None) => Some(a),
        (None, Some(b)) => Some(b.clone()),
        (None, None) => None,
    };
    let allow = signing
        .eligible
        .into_iter()
        .map(|k| AllowedKey {
            id: k.credential_id,
            kind: "public-key",
        })
        .collect();
    Ok(SignOptions {
        challenge: mixtape_signer::b64url(&p.digest),
        rp_id: rp_id(w),
        allow,
        user_verification: "required",
        timeout: 120_000,
        pending: id,
        summary,
        note,
        passkey_note,
    })
}

/// Starts sending. Without `pending`: builds the next update without pushing anything to a
/// remote (Knowledge is pushed only after the passkey tap); when it adds or changes a hook,
/// MCP server or trusted passkey the answer is the check page to show, otherwise the
/// passkey options straight away. With `pending`: the passkey options for that update
/// exactly as it was built (and shown). Answers `nothing` when machines already have all
/// of it.
pub(crate) async fn send_start(
    State(s): State<AppState>,
    Owner {
        w,
        session,
        body: Json(req),
    }: Owner<Json<SendStart>>,
) -> Result<Response, AppError> {
    let (id, note, built_state) = if req.pending.is_empty() {
        let next = next_or_settings(&req.next);
        let back = next_or_settings(&req.back);
        match build_pending(&s, &w, session.clone(), next.clone(), back).await? {
            Built::Nothing(note) => {
                return Ok(Json(NothingToSend {
                    nothing: true,
                    message: NOTHING_NEW,
                    next,
                    note,
                })
                .into_response());
            }
            Built::Kept { id, look: true, .. } => {
                return Ok(Json(LookFirst {
                    review: review_href(&id),
                })
                .into_response());
            }
            Built::Kept {
                id,
                note,
                previous,
                history,
                ..
            } => (id, note, Some((previous, history))),
        }
    } else {
        (req.pending.clone(), None, None)
    };
    let found = w
        .pending
        .lock()
        .ok()
        .and_then(|map| map.get(&id).cloned())
        .filter(|p| p.usable_by(&session));
    let Some(p) = found else {
        return Ok(forbidden("That request expired. Send again.\n"));
    };
    if p.review.needs_look() && !p.shown {
        return Ok(Json(LookFirst {
            review: review_href(&id),
        })
        .into_response());
    }
    let (previous, history) = if let Some(pair) = built_state {
        pair
    } else {
        let writer = Arc::clone(&w);
        tokio::task::spawn_blocking(move || {
            let previous = writer
                .releases
                .latest()
                .and_then(|r| decode_manifest(&r))
                .map(Box::new);
            let history = trusted_history(&writer.releases);
            (previous, history)
        })
        .await
        .map_err(|_| AppError::Internal)?
    };
    let opts = build_sign_options(&w, id, &p, previous.as_deref(), &history, note)?;
    Ok(Json(opts).into_response())
}

#[derive(Deserialize)]
pub struct SendFinish {
    credential: Signature,
    #[serde(default)]
    next: String,
    /// The update `/send/start` handed out.
    #[serde(default)]
    pending: String,
}

#[derive(Serialize)]
struct Done {
    next: String,
}

/// After the passkey signature has verified: pushes the exact Knowledge commit the
/// manifest pins (unless its upstream already holds it), then stores the signed release.
/// If the push fails, nothing is stored.
fn finish_send(
    writer: &Writer,
    knowledge: &std::path::Path,
    release: &mixtape_verify::VerifiedRelease,
) -> Result<(), String> {
    let _guard = writer
        .git
        .lock()
        .map_err(|_| "Another save is stuck.".to_owned())?;
    if writer.releases.get(release.number()).is_some() {
        return Err("Another update was sent first. Send again.".to_owned());
    }
    if let Some(source) = release.manifest().source(&SourceId::Knowledge) {
        let commit = source.commit.as_str();
        let push_failed =
            |e: String| format!("Knowledge couldn't be pushed, so nothing was sent: {e}");
        let repo = writer
            .repo(knowledge)
            .map_err(|e| keys_unreadable(&e))?
            .with_objects();
        let info = repo
            .remote_info()
            .map_err(|e| keys_unreadable(&e.to_string()))?;
        if source.remote.is_some() {
            let already_pushed = repo
                .is_pushed_with(&info, commit)
                .map_err(|e| push_failed(e.to_string()))?;
            if already_pushed != Some(true) {
                check_mcp_keys(&repo, &info, commit)?;
                repo.push_commit_with(&info, commit)
                    .map_err(|e| push_failed(e.to_string()))?;
            }
        } else {
            check_mcp_keys(&repo, &info, commit)?;
        }
    }
    writer.releases.save(release)
}

/// Checks the passkey's signature over the named pending update exactly as a client will,
/// pushes the pinned Knowledge commit if needed, and stores those same bytes for the
/// machines to fetch. Never rebuilds the update; if the signature or push fails, nothing
/// is stored.
pub(crate) async fn send_finish(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        session,
        body: Json(req),
    }: Owner<Json<SendFinish>>,
) -> Result<Response, AppError> {
    // One try per built update: a refused signature uses it up.
    let pending = w
        .pending
        .lock()
        .ok()
        .and_then(|mut map| map.remove(&req.pending))
        .filter(|p| p.usable_by(&session))
        .filter(|p| !p.review.needs_look() || p.shown);
    let Some(p) = pending else {
        return Ok(forbidden("That request expired. Send again.\n"));
    };
    let rp_id = rp_id(&w);
    let writer = Arc::clone(&w);
    let signing = tokio::task::spawn_blocking(move || trusted_signing_keys(&writer))
        .await
        .map_err(|_| AppError::Internal)?;
    let used_excluded_key = credential_in(&req.credential.credential_id, &signing.excluded);
    let signed = SignedRelease::owner(p.number, mixtape_signer::b64url(&p.bytes), req.credential);
    let hub = mixtape_verify::Hub {
        origin: w.origin(),
        rp_id: &rp_id,
    };
    let release = match mixtape_verify::verify_release(signed, &signing.eligible, &hub) {
        Ok(release) => release,
        Err(e) => {
            tracing::warn!("update {} signature refused: {e:?}", p.number);
            let msg = if used_excluded_key
                && matches!(
                    e,
                    mixtape_verify::ReleaseRefused::Signature(
                        mixtape_verify::VerifyError::UnknownKey
                    )
                ) {
                "Use an existing passkey to send this update so your machines learn to trust the new one.\n"
            } else {
                "That signature didn't check out, so nothing was sent.\n"
            };
            return Ok(forbidden(msg));
        }
    };
    if let Some(session_key) = w.auth.session_key(&headers) {
        w.auth.mark_verified(&session_key);
    }
    let writer = Arc::clone(&w);
    let knowledge = s.sources.knowledge.clone();
    tokio::task::spawn_blocking(move || finish_send(&writer, &knowledge, &release))
        .await
        .map_err(|_| AppError::Internal)?
        .map_err(AppError::Bad)?;
    s.invalidate().await;
    if let Ok(mut last) = w.last_sent.lock() {
        *last = Some((p.number, p.review.others.clone()));
    }
    tracing::warn!("update {} signed and sent", p.number);
    crate::gateway::reload(&s).await;
    let next = if req.next.is_empty() {
        p.next
    } else {
        next_or_settings(&req.next)
    };
    Ok(Json(Done { next }).into_response())
}
