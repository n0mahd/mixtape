//! Artifacts in the hub (decision 0111): the owner's pages (`pages`), the preview under
//! `/a/…` (`serve`, behind `gate`), the separate public listener (`public`), share
//! links (`share`), custom domains (`domains`) and the on/off switch (`settings`). The
//! store itself is a port ([`ArtifactStore`]) that `mixtape-fs` implements; every call
//! to it runs off the async threads.

pub(crate) mod domains;
pub(crate) mod gate;
pub(crate) mod pages;
pub mod public;
pub(crate) mod serve;
pub(crate) mod settings;
pub(crate) mod share;

use std::collections::HashMap;
use std::future::Future;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::{Arc, Mutex, RwLock};
use std::time::{SystemTime, UNIX_EPOCH};

use axum::http::header;
use axum::response::{IntoResponse, Response};
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::wire::{PublishFinish, PublishStart, Published};
use mixtape_core::artifacts::{BlobId, Publisher, SiteSlug, Target, VersionNo};

use crate::compress::NoCompress;
use crate::{AppError, AppState};

pub use public::public_router;

/// Default loopback address offered when enabling the public artifact listener from the UI.
pub const DEFAULT_PUBLIC_BIND: &str = "127.0.0.1:8787";

/// Live control over the isolated public artifact TCP listener ([`public_router`]),
/// implemented by `mixtape-hub` so UI configuration changes apply without restarting the hub.
pub trait PublicListenerControl: Send + Sync + std::fmt::Debug {
    /// Starts, rebinds (`Some(addr)`), or stops (`None`) the public artifact listener.
    ///
    /// Implementations must bind any new `TcpListener` before shutting down an existing
    /// listener so a bind failure leaves the currently working listener running.
    fn apply(
        &self,
        state: AppState,
        bind: Option<SocketAddr>,
    ) -> Pin<Box<dyn Future<Output = Result<(), String>> + Send + '_>>;
}

/// How the hub serves artifacts beyond its own pages, from `hub.toml` or UI settings.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ArtifactConfig {
    /// The share host's address, such as `https://share.example.org` (`artifact_public_url`).
    pub public_url: Option<String>,
    /// Where the public listener listens, such as `127.0.0.1:8787` (`artifact_bind`).
    pub bind: Option<String>,
    /// The DNS server domain checks ask (`artifact_dns_resolver`).
    pub dns_resolver: Option<SocketAddr>,
}

/// Live artifact serving config together with whether each field is locked by `hub.toml`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub(crate) struct LiveArtifactConfig {
    pub config: ArtifactConfig,
    /// `artifact_bind` was explicitly set in `hub.toml` (not editable from the UI).
    pub bind_from_file: bool,
    /// `artifact_public_url` was explicitly set in `hub.toml` (not editable from the UI).
    pub public_url_from_file: bool,
}

impl ArtifactConfig {
    /// The share host's name, lowercased, without scheme or port.
    #[must_use]
    pub fn public_host(&self) -> Option<String> {
        let url = self.public_url.as_deref()?;
        let rest = url
            .strip_prefix("https://")
            .or_else(|| url.strip_prefix("http://"))?;
        let host = rest.split(['/', '?', '#']).next()?;
        let host = host.rsplit_once(':').map_or(host, |(h, p)| {
            if p.bytes().all(|b| b.is_ascii_digit()) {
                h
            } else {
                host
            }
        });
        (!host.is_empty()).then(|| host.to_ascii_lowercase())
    }

    /// The share host's origin, without a trailing `/`.
    #[must_use]
    pub fn public_origin(&self) -> Option<String> {
        self.public_url
            .as_deref()
            .map(|u| u.trim_end_matches('/').to_owned())
    }

    /// The public listener is set up: public artifacts, share links and domains work.
    #[must_use]
    pub fn listener(&self) -> bool {
        self.bind.is_some()
    }
}

/// Blobs by id, with their sizes.
pub(crate) type BlobSizes = Arc<HashMap<BlobId, u64>>;

/// What artifact serving keeps between requests.
#[derive(Debug)]
pub(crate) struct Runtime {
    config: RwLock<LiveArtifactConfig>,
    listener_control: RwLock<Option<Arc<dyn PublicListenerControl>>>,
    /// Serializes live public-listener updates so bind, disk persist, and rollback never race.
    pub public_change: tokio::sync::Mutex<()>,
    pub manifests: serve::ManifestCache,
    /// The switch, by snapshot generation (`settings::enabled`).
    pub settings: Mutex<Option<(u64, bool)>>,
    /// Password checks running at once.
    pub unlock: tokio::sync::Semaphore,
    pub attempts: share::Attempts,
    /// The blobs some version of an artifact not deleted names, by store generation
    /// ([`live_blobs`]).
    pub blobs: Mutex<Option<(u64, BlobSizes)>>,
}

impl Runtime {
    pub(crate) fn new(config: ArtifactConfig) -> Self {
        Self {
            config: RwLock::new(LiveArtifactConfig {
                config,
                bind_from_file: false,
                public_url_from_file: false,
            }),
            listener_control: RwLock::new(None),
            public_change: tokio::sync::Mutex::new(()),
            manifests: serve::ManifestCache::default(),
            settings: Mutex::new(None),
            unlock: tokio::sync::Semaphore::new(2),
            attempts: share::Attempts::default(),
            blobs: Mutex::new(None),
        }
    }

    pub(crate) fn live_config(&self) -> LiveArtifactConfig {
        self.config
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }

    pub(crate) fn config(&self) -> ArtifactConfig {
        self.live_config().config
    }

    pub(crate) fn listener(&self) -> bool {
        self.config
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .config
            .listener()
    }

    pub(crate) fn bind(&self) -> Option<String> {
        self.config
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .config
            .bind
            .clone()
    }

    pub(crate) fn public_host(&self) -> Option<String> {
        self.config
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .config
            .public_host()
    }

    pub(crate) fn dns_resolver(&self) -> Option<SocketAddr> {
        self.config
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .config
            .dns_resolver
    }

    pub(crate) fn set_config(&self, next: ArtifactConfig) {
        self.config
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .config = next;
    }

    pub(crate) fn set_file_locks(&self, bind_from_file: bool, public_url_from_file: bool) {
        let mut guard = self
            .config
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.bind_from_file = bind_from_file;
        guard.public_url_from_file = public_url_from_file;
    }

    pub(crate) fn set_listener_control(&self, control: Arc<dyn PublicListenerControl>) {
        *self
            .listener_control
            .write()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = Some(control);
    }

    pub(crate) fn listener_control(&self) -> Option<Arc<dyn PublicListenerControl>> {
        self.listener_control
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }
}

pub(crate) fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

/// The store, when the hub has one and Artifacts is on.
pub(crate) fn active(s: &AppState) -> Option<Arc<dyn ArtifactStore>> {
    if settings::enabled(s) {
        s.artifacts.clone()
    } else {
        None
    }
}

/// Runs a store call off the async threads.
pub(crate) async fn blocking<T: Send + 'static>(
    f: impl FnOnce() -> Result<T, StoreError> + Send + 'static,
) -> Result<T, StoreError> {
    tokio::task::spawn_blocking(f)
        .await
        .unwrap_or_else(|_| Err(StoreError::Io("the store call stopped".into())))
}

impl From<StoreError> for AppError {
    fn from(e: StoreError) -> Self {
        match e {
            StoreError::NotFound => Self::NotFound,
            StoreError::Io(m) => {
                tracing::error!("artifact store: {m}");
                Self::Internal
            }
            other => Self::Bad(other.to_string()),
        }
    }
}

/// The blobs that some version of an artifact not deleted names, with their sizes: the
/// only ones a machine may fetch by hash. Read once per store generation. Call it off the
/// async threads.
pub(crate) fn live_blobs(rt: &Runtime, st: &dyn ArtifactStore) -> Result<BlobSizes, StoreError> {
    let generation = st.generation();
    {
        let c = rt
            .blobs
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some((g, set)) = c.as_ref()
            && *g == generation
        {
            return Ok(Arc::clone(set));
        }
    }
    let mut set = HashMap::new();
    for a in st.list(false)? {
        for n in 1..=a.latest {
            let Some(v) = VersionNo::new(n) else { continue };
            if let Some(m) = rt.manifests.get(st, &a.slug, v)? {
                set.extend(m.files.values().map(|f| (f.blob, f.size)));
            }
        }
    }
    let set = Arc::new(set);
    *rt.blobs
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) = Some((generation, Arc::clone(&set)));
    Ok(set)
}

/// Publishes a `.zip` upload as one version: checked and unpacked by
/// [`mixtape_fs::artifacts::zip::import`], then start and finish as `by` (the store applies
/// [`mixtape_core::artifacts::policy::may`], so an agent's publish to something others see
/// lands in preview). Call it off the async threads.
pub(crate) fn publish_zip(
    st: &dyn ArtifactStore,
    by: &Publisher,
    (slug, title, message): (String, Option<String>, String),
    target: Target,
    body: &[u8],
) -> Result<Published, StoreError> {
    let imported = mixtape_fs::artifacts::zip::import(st, by, body).map_err(|e| match e {
        mixtape_fs::artifacts::zip::ZipError::Store(e) => e,
        other => StoreError::Invalid(other.to_string()),
    })?;
    let started = st.start(
        by,
        PublishStart {
            slug,
            title,
            description: None,
            files: imported.files,
            config: imported.config,
            message: Some(message),
            target,
        },
    )?;
    if !started.missing.is_empty() {
        return Err(StoreError::Invalid(
            "The zip's files didn't all reach the store.".into(),
        ));
    }
    let mut published = st.finish(
        by,
        PublishFinish {
            draft: started.draft,
        },
    )?;
    let mut warnings = started.warnings;
    warnings.append(&mut published.warnings);
    published.warnings = warnings;
    Ok(published)
}

/// One version of `slug` (`v`, else the live one, else the preview, else the newest) as a
/// `.zip` download, streamed and never compressed again.
pub(crate) async fn export_zip(
    rt: Arc<Runtime>,
    st: Arc<dyn ArtifactStore>,
    slug: SiteSlug,
    v: Option<u32>,
) -> Result<Response, AppError> {
    let st2 = Arc::clone(&st);
    let s2 = slug.clone();
    let m = blocking(move || {
        let Some(a) = st2.get(&s2)? else {
            return Err(StoreError::NotFound);
        };
        let v = match v {
            Some(n) => VersionNo::new(n).ok_or(StoreError::NotFound)?,
            None => a
                .live
                .or(a.preview)
                .or_else(|| VersionNo::new(a.latest))
                .ok_or(StoreError::NotFound)?,
        };
        rt.manifests
            .get(st2.as_ref(), &s2, v)?
            .ok_or(StoreError::NotFound)
    })
    .await?;
    let name = format!("{slug}-v{}.zip", m.version);
    let body =
        serve::stream_writer(move |out| mixtape_fs::artifacts::zip::export(st.as_ref(), &m, out));
    let mut res = (
        [
            (header::CONTENT_TYPE, "application/zip".to_owned()),
            (
                header::CONTENT_DISPOSITION,
                format!("attachment; filename=\"{name}\""),
            ),
        ],
        body,
    )
        .into_response();
    res.extensions_mut().insert(NoCompress);
    Ok(res)
}

/// Starts the daily upkeep: Recently deleted past 30 days goes for good, then orphan blobs.
pub(crate) fn spawn_upkeep(store: Arc<dyn ArtifactStore>) -> tokio::task::JoinHandle<()> {
    tokio::spawn(async move {
        let mut tick = tokio::time::interval(std::time::Duration::from_hours(24));
        loop {
            tick.tick().await;
            let s = Arc::clone(&store);
            let done = blocking(move || {
                let purged = s.purge_expired(now())?;
                let gc = s.gc()?;
                Ok((purged, gc))
            })
            .await;
            match done {
                Ok((purged, gc)) if purged > 0 || gc.blobs > 0 => tracing::info!(
                    "artifacts upkeep: {purged} deleted artifacts purged, {} blobs ({} bytes) freed",
                    gc.blobs,
                    gc.bytes
                ),
                Ok(_) => {}
                Err(e) => tracing::warn!("artifacts upkeep failed: {e}"),
            }
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_share_host_is_read_from_the_url() {
        let c = |u: &str| ArtifactConfig {
            public_url: Some(u.to_owned()),
            ..ArtifactConfig::default()
        };
        assert_eq!(
            c("https://Share.Example.org/").public_host().as_deref(),
            Some("share.example.org")
        );
        assert_eq!(
            c("https://share.example.org:8443").public_host().as_deref(),
            Some("share.example.org")
        );
        assert_eq!(c("share.example.org").public_host(), None);
        assert_eq!(
            c("https://x.test/").public_origin().as_deref(),
            Some("https://x.test")
        );
    }
}
