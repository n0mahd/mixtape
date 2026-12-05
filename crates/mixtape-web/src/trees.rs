//! `GET /api/source/{key}/{commit}[?have=<tree>]`: a paired machine fetches the tree an
//! update pins from the hub, so it needs no git remote or credentials of its own (decision
//! 00XX). With `have`, the tree of an earlier update the machine already holds, the pack
//! leaves out what that tree has (decision "Coalesced Live release worker, batched git
//! reads, and cached delta tree packs").
//!
//! Security invariants:
//! - Strictly requires a valid paired machine token (`Clients::authenticate`, never
//!   unauthenticated, never a gateway or CLI admin token), behind the hub's Tailscale
//!   peer-UID login middleware. Checked on every request, before the cache is touched.
//! - Serves ONLY commits pinned by a stored `VerifiedRelease` whose passkey signature
//!   checks out against the hub's enrolled owner keys for this hub's origin. `have` is
//!   honoured only when it is a full object id that such an update pins as this same
//!   source's tree; anything else is ignored and the whole tree is sent.
//! - Validates the tree (`mixtape_git::Repo::validate_tree`: file-count and total-byte
//!   caps, allowed file/symlink modes only, no absolute/`..`/`.git` paths, no symlinks
//!   escaping the tree) BEFORE packing and streaming. A machine checks the complete tree
//!   again after unpacking, whether the pack was whole or a delta.
//! - Bounds concurrency (`MAX_CONCURRENT_PACKS`), memory (`CHUNK * CHUNKS_AHEAD` for a
//!   streamed pack, [`PackCache`]'s byte budget for kept ones), and streamed pack size
//!   (`MAX_PACK_BYTES`).

use std::collections::VecDeque;
use std::io::Read as _;
use std::pin::Pin;
use std::sync::{Arc, Mutex, PoisonError};
use std::task::{Context, Poll};

use axum::body::{Body, Bytes};
use axum::extract::{Path, RawQuery, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use mixtape_core::release::{OwnerKey, SourceId};
use tokio::sync::OwnedSemaphorePermit;

use crate::release::Store;
use crate::{AppError, AppState};

/// How much of a pack the hub reads ahead of a slow machine: chunks of this size, at
/// most [`CHUNKS_AHEAD`] of them waiting, so memory stays bounded whatever the size.
const CHUNK: usize = 64 * 1024;
const CHUNKS_AHEAD: usize = 4;

/// Maximum concurrent tree-pack streams served by the hub at once, so a flood of
/// requests cannot spawn unbounded `git pack-objects` processes or exhaust blocking threads.
pub(crate) const MAX_CONCURRENT_PACKS: usize = 4;

/// The largest pack the hub keeps in memory for the next machine; larger ones stream.
const KEEP_PACK_BYTES: usize = 16 << 20;
/// What all kept packs may take together, and how many are kept. The total still holds
/// one pack of the largest size kept, so every keepable pack fits.
const KEPT_BYTES: usize = 16 << 20;
const KEPT_PACKS: usize = 16;
const _: () = assert!(KEPT_BYTES >= KEEP_PACK_BYTES);

/// The tree some stored, signature-verified update (`VerifiedRelease`) pins for `id` at
/// `commit`, newest update first. None when no verified update pins that commit for that
/// source.
#[must_use]
pub fn pinned_tree(
    store: &Store,
    keys: &[OwnerKey],
    hub: &mixtape_verify::Hub,
    id: &SourceId,
    commit: &str,
) -> Option<String> {
    pinned(store, keys, hub, id, commit, |source| {
        (source.commit.as_str() == commit).then(|| source.tree.as_str().to_owned())
    })
}

/// Whether some stored, signature-verified update pins `tree` as `id`'s tree.
#[must_use]
pub fn tree_is_pinned(
    store: &Store,
    keys: &[OwnerKey],
    hub: &mixtape_verify::Hub,
    id: &SourceId,
    tree: &str,
) -> bool {
    pinned(store, keys, hub, id, tree, |source| {
        (source.tree.as_str() == tree).then_some(())
    })
    .is_some()
}

/// The first `found` answer for `id`'s source in a stored, verified update whose bytes
/// hold `needle` (a full object id), newest update first.
fn pinned<T>(
    store: &Store,
    keys: &[OwnerKey],
    hub: &mixtape_verify::Hub,
    id: &SourceId,
    needle: &str,
    found: impl Fn(&mixtape_core::release::Source) -> Option<T>,
) -> Option<T> {
    if mixtape_git::check_oid(needle).is_err() || keys.is_empty() {
        return None;
    }
    let needle = needle.as_bytes();
    let numbers = store.numbers();
    let first_owner = numbers
        .iter()
        .copied()
        .find(|n| store.get(*n).is_some_and(|r| r.signature.is_some()));
    numbers.into_iter().rev().find_map(|n| {
        let signed = store.get(n)?;
        // Cheap pre-filter on raw base64-decoded bytes (no JSON parsing) so 404 requests
        // never trigger O(N) signature verifications across old releases.
        let raw = crate::distribute::decode_b64(&signed.manifest)?;
        if !raw.windows(needle.len()).any(|w| w == needle) {
            return None;
        }
        let verified = if signed.delegated.is_some() {
            let prior = first_owner.filter(|first| *first < n)?;
            mixtape_verify::verify_stored_release(&signed, hub.origin, keys, Some(prior)).ok()?
        } else {
            mixtape_verify::verify_release(signed, keys, hub).ok()?
        };
        let manifest = verified.manifest();
        if manifest.hub != hub.origin {
            return None;
        }
        found(manifest.source(id)?)
    })
}

/// What packing one tree came to: kept bytes, a verdict that it can't be served, or a
/// pack too large to keep, which each request streams itself.
#[derive(Debug)]
enum Packed {
    Bytes(Bytes),
    Unsafe(String),
    Large,
}

/// Which pack: the source, the tree, the tree left out (if any) and the limits checked.
type PackKey = (String, String, Option<String>, mixtape_git::TreeLimits);
type Slot = Arc<tokio::sync::OnceCell<Arc<Packed>>>;

/// Verified tree packs and verdicts, newest use last: machines fetching the same update
/// together get the bytes the first one made, without git. Keyed by object ids, so an
/// entry never goes stale; bounded by count and bytes, oldest use dropped first.
#[derive(Debug, Default)]
pub(crate) struct PackCache {
    slots: Mutex<VecDeque<(PackKey, Slot)>>,
}

impl PackCache {
    /// The slot for `key`, made if new, moved to newest.
    fn slot(&self, key: &PackKey) -> Slot {
        let mut slots = self.slots.lock().unwrap_or_else(PoisonError::into_inner);
        let slot = match slots.iter().position(|(k, _)| k == key) {
            Some(i) => slots.remove(i).map_or_default(|(_, s)| s),
            None => Slot::default(),
        };
        slots.push_back((key.clone(), Arc::clone(&slot)));
        slot
    }

    /// Drops the oldest entries until the count and the bytes kept are within bounds.
    fn trim(&self) {
        let mut slots = self.slots.lock().unwrap_or_else(PoisonError::into_inner);
        let size = |s: &Slot| match s.get().map(AsRef::as_ref) {
            Some(Packed::Bytes(b)) => b.len(),
            _ => 0,
        };
        let mut total: usize = slots.iter().map(|(_, s)| size(s)).sum();
        while slots.len() > KEPT_PACKS || total > KEPT_BYTES {
            let Some((_, s)) = slots.pop_front() else {
                break;
            };
            total -= size(&s);
        }
    }
}

/// Validates `tree` and packs it (leaving out `have`'s objects), keeping the bytes when
/// they are small enough. Err for a tree the hub doesn't have (404) or a git failure.
fn pack(
    repo: &mixtape_git::Repo,
    tree: &str,
    have: Option<&str>,
    limits: mixtape_git::TreeLimits,
) -> Result<Packed, Option<mixtape_git::GitError>> {
    match repo.validate_tree(tree, limits) {
        Ok(()) => {}
        Err(mixtape_git::GitError::WrongTree) => return Err(None),
        Err(e @ mixtape_git::GitError::UnsafeTree(_)) => return Ok(Packed::Unsafe(e.to_string())),
        Err(e) => return Err(Some(e)),
    }
    let read = |have: Option<&str>| -> Result<Option<Vec<u8>>, mixtape_git::GitError> {
        let pack = repo.pack_tree_since(tree, have, mixtape_git::MAX_PACK_BYTES)?;
        let mut bytes = Vec::new();
        pack.take(KEEP_PACK_BYTES as u64 + 1)
            .read_to_end(&mut bytes)?;
        Ok((bytes.len() <= KEEP_PACK_BYTES).then_some(bytes))
    };
    // A `have` the hub can't pack against (gone from its repo) falls back to the whole tree.
    let bytes = match read(have) {
        Err(_) if have.is_some() => read(None),
        other => other,
    }
    .map_err(Some)?;
    Ok(bytes.map_or(Packed::Large, |b| Packed::Bytes(Bytes::from(b))))
}

fn refuse(status: StatusCode, msg: &'static str) -> Response {
    (status, msg).into_response()
}

fn missing() -> Response {
    refuse(
        StatusCode::NOT_FOUND,
        "No update pins that commit for this source, or the hub no longer has it.\n",
    )
}

fn busy() -> Response {
    refuse(
        StatusCode::SERVICE_UNAVAILABLE,
        "The hub is busy sending updates. Try again in a moment.\n",
    )
}

fn pack_response(body: Body) -> Response {
    let mut res = body.into_response();
    res.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/x-git-packed-objects"),
    );
    res
}

/// The tree a stored, verified update pins for `id` at `commit`, and `have` when it is a
/// tree such an update pins for the same source (else None: the whole tree goes).
async fn lookup(
    w: &crate::Writer,
    id: &SourceId,
    commit: &str,
    have: Option<String>,
) -> Result<Option<(String, Option<String>)>, AppError> {
    let store = w.releases.clone();
    let keys = w.signer.owner_keys();
    let origin = w.origin().to_owned();
    let rp_id = crate::distribute::rp_id(w);
    let (wanted, source) = (commit.to_owned(), id.clone());
    tokio::task::spawn_blocking(move || {
        let hub = mixtape_verify::Hub {
            origin: &origin,
            rp_id: &rp_id,
        };
        let tree = pinned_tree(&store, &keys, &hub, &source, &wanted)?;
        let have = have.filter(|h| {
            *h != tree
                && mixtape_git::check_oid(h).is_ok()
                && tree_is_pinned(&store, &keys, &hub, &source, h)
        });
        Some((tree, have))
    })
    .await
    .map_err(|_| AppError::Internal)
}

/// The pack for `key` from the cache, made by this request when nobody has yet: one
/// request packs, others asking for the same pack meanwhile wait for its bytes.
/// Why a pack wasn't made.
enum NotMade {
    Busy,
    Missing,
    Failed,
}

impl NotMade {
    fn response(self) -> Response {
        match self {
            Self::Busy => busy(),
            Self::Missing => missing(),
            Self::Failed => AppError::Internal.into_response(),
        }
    }
}

async fn packed(
    s: &AppState,
    w: &Arc<crate::Writer>,
    key: &PackKey,
    root: &std::path::Path,
) -> Result<Arc<Packed>, NotMade> {
    let slot = w.packs.slot(key);
    let made = slot
        .get_or_try_init(|| async {
            let Ok(permit) = Arc::clone(&s.tree_packs).try_acquire_owned() else {
                return Err(NotMade::Busy);
            };
            let writer = Arc::clone(w);
            let (source, tree, have, limits) = key.clone();
            let root = root.to_path_buf();
            let made = tokio::task::spawn_blocking(move || {
                let _permit = permit;
                let repo = writer.repo(&root).map_err(|_| None)?;
                pack(&repo, &tree, have.as_deref(), limits)
            })
            .await
            .map_err(|_| NotMade::Failed)?;
            match made {
                Ok(p) => Ok(Arc::new(p)),
                Err(None) => Err(NotMade::Missing),
                Err(Some(e)) => {
                    tracing::error!("couldn't pack the {source} tree {}: {e}", key.1);
                    Err(NotMade::Failed)
                }
            }
        })
        .await
        .map(Arc::clone);
    w.packs.trim();
    made
}

pub(crate) async fn api_source(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((key, commit)): Path<(String, String)>,
    RawQuery(query): RawQuery,
) -> Result<Response, AppError> {
    let w = s.writer.as_ref().ok_or(AppError::NotFound)?;
    // Every request, before anything else (the cache included).
    let Some(client) = w.clients.authenticate(&headers) else {
        return Ok(refuse(StatusCode::UNAUTHORIZED, "Unknown client token.\n"));
    };
    if mixtape_git::check_oid(&commit).is_err() {
        return Ok(refuse(
            StatusCode::NOT_FOUND,
            "That isn't a full commit id.\n",
        ));
    }
    let have = query.as_deref().and_then(|q| {
        form_urlencoded::parse(q.as_bytes())
            .find(|(k, _)| k == "have")
            .map(|(_, v)| v.into_owned())
    });
    let id = SourceId::from_key(&key);
    let root = match &id {
        Some(SourceId::Knowledge) => Some(s.sources.knowledge.clone()),
        Some(SourceId::PublicSkills) => s.sources.public_skills.clone(),
        _ => None,
    };
    let (Some(id), Some(root)) = (id, root) else {
        return Ok(refuse(
            StatusCode::NOT_FOUND,
            "This hub has no such source.\n",
        ));
    };
    let Some((tree, have)) = lookup(w, &id, &commit, have).await? else {
        return Ok(missing());
    };
    let limits = mixtape_git::TreeLimits::DEFAULT;
    let cache_key: PackKey = (key.clone(), tree.clone(), have.clone(), limits);
    let made = match packed(&s, w, &cache_key, &root).await {
        Ok(made) => made,
        Err(why) => return Ok(why.response()),
    };
    let body = match made.as_ref() {
        Packed::Unsafe(why) => {
            tracing::warn!("refused to serve {key} tree at {commit}: {why}");
            return Ok(refuse(
                StatusCode::UNPROCESSABLE_ENTITY,
                "The pinned tree failed safety checks and cannot be served.\n",
            ));
        }
        Packed::Bytes(bytes) => Body::from(bytes.clone()),
        Packed::Large => {
            let Ok(permit) = Arc::clone(&s.tree_packs).try_acquire_owned() else {
                return Ok(busy());
            };
            let repo = w.repo(&root).map_err(|_| AppError::Internal)?;
            let pack = repo
                .pack_tree_since(&tree, have.as_deref(), mixtape_git::MAX_PACK_BYTES)
                .map_err(|e| {
                    tracing::error!("couldn't pack the {key} tree at {commit}: {e}");
                    AppError::Internal
                })?;
            Body::new(PackBody::stream(pack, permit))
        }
    };
    tracing::info!(
        "sending the {key} tree at {commit}{} to {} ({})",
        if have.is_some() { " (what's new)" } else { "" },
        client.machine,
        client.user
    );
    Ok(pack_response(body))
}

/// A response body fed by a blocking thread reading `git pack-objects`.
struct PackBody {
    rx: tokio::sync::mpsc::Receiver<Result<Bytes, std::io::Error>>,
}

impl PackBody {
    fn stream(mut pack: mixtape_git::TreePack, permit: OwnedSemaphorePermit) -> Self {
        let (tx, rx) = tokio::sync::mpsc::channel(CHUNKS_AHEAD);
        tokio::task::spawn_blocking(move || {
            let _permit = permit;
            loop {
                let mut buf = vec![0; CHUNK];
                let sent = match pack.read(&mut buf) {
                    Ok(0) => break,
                    Ok(n) => {
                        buf.truncate(n);
                        tx.blocking_send(Ok(Bytes::from(buf)))
                    }
                    Err(e) => {
                        let _ = tx.blocking_send(Err(e));
                        break;
                    }
                };
                // The machine went away: dropping the pack stops git and releases the permit.
                if sent.is_err() {
                    break;
                }
            }
        });
        Self { rx }
    }
}

impl http_body::Body for PackBody {
    type Data = Bytes;
    type Error = std::io::Error;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<http_body::Frame<Bytes>, Self::Error>>> {
        self.rx
            .poll_recv(cx)
            .map(|chunk| chunk.map(|r| r.map(http_body::Frame::data)))
    }
}
