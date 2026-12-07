//! Reads the repositories skills were installed from, anonymously, through GitHub's REST
//! API, the way the owner's T3 Code does: a repository's whole tree once per check, a
//! folder's tree by its SHA, and each file by its blob SHA. Everything named by a SHA is
//! checked against it, so bytes GitHub (or anything between) changed are never used.
//!
//! Every request has a 10 second limit and a size cap. GitHub allows 60 requests an hour
//! without signing in; when it says the limit is used up, nothing more is asked until the
//! time it gives. Redirects (renamed repositories) are followed only to the API's own origin
//! (scheme, host and port).

use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime};

use base64::Engine as _;
use mixtape_fs::lock::{TreeItem, git_blob_sha, git_tree_sha};
use serde::Deserialize;

/// The real API. Tests point the hub at a stand-in on 127.0.0.1 instead.
pub(crate) const API: &str = "https://api.github.com";
/// Raw file host for public repositories. Every response is checked against its git blob
/// SHA before use, and any miss or mismatch falls back to the REST blob endpoint.
const RAW_API: &str = "https://raw.githubusercontent.com";
const TIMEOUT: Duration = Duration::from_secs(10);
/// The largest tree listing read (GitHub caps a recursive listing near 7 MB).
const MAX_TREE_BYTES: usize = 10 * 1024 * 1024;
/// The largest file fetched, before base64 (as JSON it is a third bigger).
pub(crate) const MAX_BLOB_BYTES: usize = 5 * 1024 * 1024;
/// Fetched files kept in memory, by SHA, for previews and the update itself.
const MAX_CACHED_BYTES: usize = 32 * 1024 * 1024;
/// Used when GitHub says the limit is used up but not until when.
const DEFAULT_PAUSE: Duration = Duration::from_mins(1);

/// Why GitHub couldn't answer.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Problem {
    /// The unsigned-in limit is used up until this time.
    RateLimited(SystemTime),
    /// No such repository, branch or object, or a private repository.
    NotFound,
    /// Too big to read within Mixtape's limits.
    TooBig,
    /// GitHub couldn't be reached or answered with something unexpected.
    Unavailable,
}

impl Problem {
    /// A sentence for the owner.
    pub(crate) fn sentence(&self) -> String {
        match self {
            Self::RateLimited(at) => format!(
                "GitHub's limit for checks without signing in is used up. Try again after {} UTC.",
                clock(*at)
            ),
            Self::NotFound => {
                "GitHub doesn't have that repository or branch (or it is private).".to_owned()
            }
            Self::TooBig => "The source is too big to check.".to_owned(),
            Self::Unavailable => "GitHub couldn't be reached. Try again later.".to_owned(),
        }
    }
}

/// `HH:MM` of a time, in UTC.
pub(crate) fn clock(at: SystemTime) -> String {
    let secs = at
        .duration_since(SystemTime::UNIX_EPOCH)
        .map_or(0, |d| d.as_secs());
    format!("{:02}:{:02}", (secs / 3600) % 24, (secs / 60) % 60)
}

/// One entry of a tree listing.
#[derive(Clone, Debug, Deserialize)]
pub(crate) struct Entry {
    pub path: String,
    pub mode: String,
    /// `blob` for a file or link, `tree` for a folder, `commit` for a submodule.
    #[serde(rename = "type")]
    pub kind: String,
    pub sha: String,
    /// Byte size reported by GitHub for `blob` entries, when present.
    #[serde(default)]
    pub size: Option<u64>,
}

#[derive(Clone, Debug, Deserialize)]
pub(crate) struct RepoTree {
    pub sha: String,
    #[serde(default)]
    pub truncated: bool,
    pub tree: Vec<Entry>,
}

#[derive(Deserialize)]
struct Blob {
    content: String,
    encoding: String,
}

/// The anonymous GitHub reader, with its rate-limit pause and file cache.
#[derive(Debug)]
pub(crate) struct GitHub {
    client: Option<reqwest::Client>,
    api: String,
    raw_client: Option<reqwest::Client>,
    raw_api: Option<String>,
    paused_until: Mutex<Option<SystemTime>>,
    blobs: Mutex<BlobCache>,
}

#[derive(Debug, Default)]
struct BlobCache {
    bytes: usize,
    order: Vec<String>,
    by_sha: HashMap<String, Arc<[u8]>>,
}

pub(crate) fn is_sha(s: &str) -> bool {
    s.len() == 40 && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// Percent-encodes everything but unreserved characters, so a ref is one path segment.
fn segment(s: &str) -> String {
    s.bytes().fold(String::new(), |mut out, b| {
        if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'.' | b'_' | b'~') {
            out.push(char::from(b));
        } else {
            use std::fmt::Write as _;
            let _ = write!(out, "%{b:02X}");
        }
        out
    })
}

/// Whether a redirect to `next` stays on `base`'s origin: the same scheme, host and port.
/// A base without a host allows none.
fn same_origin(base: Option<&reqwest::Url>, next: &reqwest::Url) -> bool {
    let Some(base) = base.filter(|b| b.host_str().is_some()) else {
        return false;
    };
    base.scheme() == next.scheme()
        && base.host_str() == next.host_str()
        && base.port_or_known_default() == next.port_or_known_default()
}

/// Percent-encodes each path segment while preserving `/` separators.
fn encode_path(path: &str) -> String {
    path.split('/').map(segment).collect::<Vec<_>>().join("/")
}

/// Builds a client whose redirects never leave `origin`.
fn build_origin_client(origin: &str) -> Option<reqwest::Client> {
    let base = reqwest::Url::parse(origin).ok();
    let policy = reqwest::redirect::Policy::custom(move |attempt| {
        if same_origin(base.as_ref(), attempt.url()) && attempt.previous().len() < 3 {
            attempt.follow()
        } else {
            attempt.stop()
        }
    });
    reqwest::Client::builder()
        .timeout(TIMEOUT)
        .connect_timeout(TIMEOUT)
        .redirect(policy)
        .user_agent("mixtape-hub-skill-updates")
        .build()
        .map_err(|e| tracing::warn!("no HTTP client for skill updates: {e}"))
        .ok()
}

impl GitHub {
    pub(crate) fn new(api: &str) -> Self {
        let trimmed = api.trim_end_matches('/');
        let raw_api = (trimmed == API).then_some(RAW_API);
        Self::new_with_raw(trimmed, raw_api)
    }

    pub(crate) fn new_with_raw(api: &str, raw_api: Option<&str>) -> Self {
        let api = api.trim_end_matches('/').to_owned();
        let client = build_origin_client(&api);
        let raw_api = raw_api.map(|s| s.trim_end_matches('/').to_owned());
        let raw_client = raw_api.as_deref().and_then(build_origin_client);
        Self {
            client,
            api,
            raw_client,
            raw_api,
            paused_until: Mutex::new(None),
            blobs: Mutex::new(BlobCache::default()),
        }
    }

    /// A GET of the API; `Ok(None)` when GitHub says there is no such thing.
    async fn get(&self, endpoint: &str, cap: usize) -> Result<Option<Vec<u8>>, Problem> {
        let now = SystemTime::now();
        if let Some(until) = *self.paused_until.lock().map_err(|_| Problem::Unavailable)?
            && now < until
        {
            return Err(Problem::RateLimited(until));
        }
        let client = self.client.as_ref().ok_or(Problem::Unavailable)?;
        let mut res = client
            .get(format!("{}/{endpoint}", self.api))
            .header("accept", "application/vnd.github+json")
            .header("x-github-api-version", "2022-11-28")
            .send()
            .await
            .map_err(|e| {
                tracing::info!("GitHub request failed: {e}");
                Problem::Unavailable
            })?;
        if let Some(until) = rate_limited_until(&res, now) {
            if let Ok(mut p) = self.paused_until.lock() {
                *p = Some(until);
            }
            return Err(Problem::RateLimited(until));
        }
        let status = res.status().as_u16();
        // A 422 is GitHub refusing a ref or SHA it doesn't know.
        if status == 404 || status == 422 {
            return Ok(None);
        }
        if status != 200 {
            return Err(Problem::Unavailable);
        }
        if res.content_length().is_some_and(|n| n > cap as u64) {
            return Err(Problem::TooBig);
        }
        let mut body = Vec::new();
        while let Some(chunk) = res.chunk().await.map_err(|_| Problem::Unavailable)? {
            if body.len() + chunk.len() > cap {
                return Err(Problem::TooBig);
            }
            body.extend_from_slice(&chunk);
        }
        Ok(Some(body))
    }

    async fn tree(
        &self,
        owner: &str,
        repo: &str,
        treeish: &str,
    ) -> Result<Option<RepoTree>, Problem> {
        let endpoint = format!(
            "repos/{owner}/{repo}/git/trees/{}?recursive=1",
            segment(treeish)
        );
        let Some(body) = self.get(&endpoint, MAX_TREE_BYTES).await? else {
            return Ok(None);
        };
        serde_json::from_slice(&body)
            .map(Some)
            .map_err(|_| Problem::Unavailable)
    }

    /// Whether GitHub's rate-limit pause window is currently active.
    pub(crate) fn is_rate_limited(&self) -> bool {
        let now = SystemTime::now();
        self.paused_until
            .lock()
            .ok()
            .and_then(|g| *g)
            .is_some_and(|until| now < until)
    }

    /// The repository's whole tree at `git_ref`, or its default branch. One request.
    pub(crate) async fn repo_tree(
        &self,
        owner: &str,
        repo: &str,
        git_ref: Option<&str>,
    ) -> Result<RepoTree, Problem> {
        self.tree(owner, repo, git_ref.unwrap_or("HEAD"))
            .await?
            .ok_or(Problem::NotFound)
    }

    /// Alias of [`Self::repo_tree`]: lists a GitHub repository's tree at `git_ref` (or `HEAD`).
    pub(crate) async fn list_tree(
        &self,
        owner: &str,
        repo: &str,
        git_ref: Option<&str>,
    ) -> Result<RepoTree, Problem> {
        self.repo_tree(owner, repo, git_ref).await
    }

    /// Every file under the tree with this SHA, checked against it; `Ok(None)` when GitHub
    /// no longer has it.
    pub(crate) async fn tree_by_sha(
        &self,
        owner: &str,
        repo: &str,
        sha: &str,
    ) -> Result<Option<RepoTree>, Problem> {
        if !is_sha(sha) {
            return Ok(None);
        }
        let Some(tree) = self.tree(owner, repo, sha).await? else {
            return Ok(None);
        };
        let items: Vec<TreeItem> = tree
            .tree
            .iter()
            .filter(|e| e.kind != "tree")
            .map(|e| TreeItem {
                path: e.path.clone(),
                mode: e.mode.clone(),
                sha: e.sha.clone(),
            })
            .collect();
        if tree.truncated || tree.sha != sha || git_tree_sha(&items) != sha {
            return Err(Problem::Unavailable);
        }
        Ok(Some(tree))
    }

    /// A file's bytes by its blob SHA, checked against it.
    pub(crate) async fn blob(
        &self,
        owner: &str,
        repo: &str,
        sha: &str,
    ) -> Result<Arc<[u8]>, Problem> {
        if !is_sha(sha) {
            return Err(Problem::NotFound);
        }
        if let Some(b) = self.cached(sha) {
            return Ok(b);
        }
        let endpoint = format!("repos/{owner}/{repo}/git/blobs/{sha}");
        let body = self
            .get(&endpoint, MAX_BLOB_BYTES / 3 * 4 + 64 * 1024)
            .await?
            .ok_or(Problem::NotFound)?;
        let blob: Blob = serde_json::from_slice(&body).map_err(|_| Problem::Unavailable)?;
        let bytes = if blob.encoding == "base64" {
            let clean: String = blob
                .content
                .chars()
                .filter(|c| !c.is_whitespace())
                .collect();
            base64::engine::general_purpose::STANDARD
                .decode(clean)
                .map_err(|_| Problem::Unavailable)?
        } else {
            blob.content.into_bytes()
        };
        // Content addressing: bytes that don't hash to the SHA asked for are never used.
        if git_blob_sha(&bytes) != sha {
            return Err(Problem::Unavailable);
        }
        let bytes: Arc<[u8]> = bytes.into();
        self.remember(sha, &bytes);
        Ok(bytes)
    }

    /// Fetches raw file bytes from `raw.githubusercontent.com` and accepts them only if
    /// their git blob SHA matches `sha`. Returns `None` on any miss, error, or mismatch
    /// so the caller can fall back to the SHA-addressed REST blob endpoint.
    async fn raw_blob(
        &self,
        owner: &str,
        repo: &str,
        git_ref: Option<&str>,
        repo_path: &str,
        sha: &str,
    ) -> Option<Arc<[u8]>> {
        let (client, raw_api) = (self.raw_client.as_ref()?, self.raw_api.as_deref()?);
        let ref_path = encode_path(git_ref.unwrap_or("HEAD"));
        let file_path = encode_path(repo_path);
        let url = format!("{raw_api}/{owner}/{repo}/{ref_path}/{file_path}");
        let mut res = client.get(url).send().await.ok()?;
        if res.status().as_u16() != 200 {
            return None;
        }
        if res
            .content_length()
            .is_some_and(|n| n > MAX_BLOB_BYTES as u64)
        {
            return None;
        }
        let mut body = Vec::new();
        while let Some(chunk) = res.chunk().await.ok()? {
            if body.len() + chunk.len() > MAX_BLOB_BYTES {
                return None;
            }
            body.extend_from_slice(&chunk);
        }
        if git_blob_sha(&body) != sha {
            return None;
        }
        Some(body.into())
    }

    /// A file's bytes at `repo_path` on `git_ref`, verified against `sha`. Tries the raw
    /// host first (when configured) so discovering multi-skill repositories does not burn
    /// the 60/hr unauthenticated REST API quota on individual blobs; falls back to
    /// [`Self::blob`] on any miss or SHA mismatch.
    pub(crate) async fn blob_at(
        &self,
        owner: &str,
        repo: &str,
        git_ref: Option<&str>,
        repo_path: &str,
        sha: &str,
    ) -> Result<Arc<[u8]>, Problem> {
        if !is_sha(sha) {
            return Err(Problem::NotFound);
        }
        if let Some(b) = self.cached(sha) {
            return Ok(b);
        }
        if let Some(bytes) = self.raw_blob(owner, repo, git_ref, repo_path, sha).await {
            self.remember(sha, &bytes);
            return Ok(bytes);
        }
        self.blob(owner, repo, sha).await
    }

    /// Keeps bytes known to have this SHA (the owner's own copy of a file, say), so a
    /// later step never fetches them.
    pub(crate) fn remember(&self, sha: &str, bytes: &Arc<[u8]>) {
        let Ok(mut c) = self.blobs.lock() else { return };
        if c.by_sha.contains_key(sha) || bytes.len() > MAX_CACHED_BYTES / 4 {
            return;
        }
        c.bytes += bytes.len();
        c.order.push(sha.to_owned());
        c.by_sha.insert(sha.to_owned(), Arc::clone(bytes));
        while c.bytes > MAX_CACHED_BYTES && !c.order.is_empty() {
            let old = c.order.remove(0);
            if let Some(b) = c.by_sha.remove(&old) {
                c.bytes -= b.len();
            }
        }
    }

    pub(crate) fn cached(&self, sha: &str) -> Option<Arc<[u8]>> {
        self.blobs.lock().ok()?.by_sha.get(sha).cloned()
    }
}

/// When GitHub says the limit is used up: from `retry-after`, else
/// `x-ratelimit-reset` with `x-ratelimit-remaining: 0`. A 429 is always a limit; a 403
/// without those headers is a refusal of another kind.
fn rate_limited_until(res: &reqwest::Response, now: SystemTime) -> Option<SystemTime> {
    let status = res.status().as_u16();
    if status != 403 && status != 429 {
        return None;
    }
    let header = |name: &str| {
        res.headers()
            .get(name)
            .and_then(|v| v.to_str().ok())
            .and_then(|v| v.trim().parse::<u64>().ok())
    };
    if let Some(secs) = header("retry-after").filter(|s| *s > 0) {
        return Some(now + Duration::from_secs(secs.min(86_400)));
    }
    if header("x-ratelimit-remaining") != Some(0) {
        return (status == 429).then(|| now + DEFAULT_PAUSE);
    }
    let reset = header("x-ratelimit-reset")
        .map(|s| SystemTime::UNIX_EPOCH + Duration::from_secs(s))
        .filter(|t| *t > now && *t < now + Duration::from_hours(24));
    Some(reset.unwrap_or(now + DEFAULT_PAUSE))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn refs_are_one_segment() {
        assert_eq!(segment("feature/x+y@1"), "feature%2Fx%2By%401");
        assert_eq!(segment("v1.2_3-a"), "v1.2_3-a");
    }

    #[test]
    fn redirects_stay_on_the_apis_origin() {
        let url = |s: &str| reqwest::Url::parse(s).unwrap();
        let base = url("https://api.github.com");
        assert!(same_origin(
            Some(&base),
            &url("https://api.github.com/repositories/1/git/trees/HEAD")
        ));
        assert!(same_origin(
            Some(&base),
            &url("https://api.github.com:443/x")
        ));
        for other in [
            "http://api.github.com/x",
            "https://api.github.com:8443/x",
            "https://evil.test/x",
        ] {
            assert!(!same_origin(Some(&base), &url(other)), "{other}");
        }
        // A base without a host follows nothing, not even another hostless URL.
        let hostless = url("unix:/run/api");
        assert!(!same_origin(Some(&hostless), &url("unix:/run/other")));
        assert!(!same_origin(None, &url("https://api.github.com/x")));
    }

    #[test]
    fn clock_is_utc() {
        let t = SystemTime::UNIX_EPOCH
            + Duration::from_hours(498_816)
            + Duration::from_mins(14 * 60 + 5);
        assert_eq!(clock(t), "14:05");
    }

    #[tokio::test]
    async fn blob_at_prefers_raw_host_and_falls_back_on_sha_mismatch() {
        use std::sync::atomic::{AtomicUsize, Ordering};

        use axum::{Router, routing::get};

        let good = b"---\nname: good\ndescription: ok\n---\nbody\n";
        let good_sha = git_blob_sha(good);
        let stale = b"---\nname: stale\ndescription: moved\n---\nnew body\n";
        let stale_sha = git_blob_sha(stale);

        let api_hits = Arc::new(AtomicUsize::new(0));
        let api_hits_route = Arc::clone(&api_hits);
        let stale_b64 = base64::engine::general_purpose::STANDARD.encode(stale);
        let stale_sha_route = stale_sha.clone();

        let app = Router::new()
            .route(
                "/raw/acme/skills/main/skills/good/SKILL.md",
                get(move || async move { good.as_slice() }),
            )
            .route(
                "/raw/acme/skills/main/skills/stale/SKILL.md",
                get(|| async { b"stale-cdn-bytes".as_slice() }),
            )
            .route(
                "/repos/acme/skills/git/blobs/{sha}",
                get(
                    move |axum::extract::Path(sha): axum::extract::Path<String>| {
                        let api_hits_route = Arc::clone(&api_hits_route);
                        let stale_b64 = stale_b64.clone();
                        let stale_sha_route = stale_sha_route.clone();
                        async move {
                            api_hits_route.fetch_add(1, Ordering::SeqCst);
                            if sha == stale_sha_route {
                                axum::Json(serde_json::json!({
                                    "content": stale_b64,
                                    "encoding": "base64",
                                }))
                            } else {
                                axum::Json(serde_json::json!({
                                    "content": "",
                                    "encoding": "base64",
                                }))
                            }
                        }
                    },
                ),
            );

        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });

        let base = format!("http://{addr}");
        let raw = format!("http://{addr}/raw");
        let gh = GitHub::new_with_raw(&base, Some(&raw));

        // Raw hit with matching SHA skips the REST API blob endpoint completely.
        let got = gh
            .blob_at(
                "acme",
                "skills",
                Some("main"),
                "skills/good/SKILL.md",
                &good_sha,
            )
            .await
            .unwrap();
        assert_eq!(&got[..], good);
        assert_eq!(api_hits.load(Ordering::SeqCst), 0);

        // Raw response with mismatched SHA is rejected and falls back to REST blob API.
        let got_stale = gh
            .blob_at(
                "acme",
                "skills",
                Some("main"),
                "skills/stale/SKILL.md",
                &stale_sha,
            )
            .await
            .unwrap();
        assert_eq!(&got_stale[..], stale);
        assert_eq!(api_hits.load(Ordering::SeqCst), 1);

        server.abort();
    }
}
