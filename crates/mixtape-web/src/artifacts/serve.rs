//! Serving one version of an artifact: resolve the path ([`route::resolve`]), then the
//! file, streamed from the store with a strong `ETag` (its SHA-256) and `304 Not
//! Modified`, a Markdown file rendered (or its source with `?raw`), a folder listing, a
//! redirect kept inside the site, or the site's 404. Headers by surface come from
//! [`super::gate`].

use std::collections::HashMap;
use std::io::{self, Read, Write};
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};

use axum::body::{Body, Bytes};
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use http_body::Frame;
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::route::{self, Resolution};
use mixtape_core::artifacts::{BlobId, FileEntry, FilePath, SiteSlug, VersionManifest, VersionNo};

use super::gate::{self, ArtifactResponse, Surface};

/// Manifests read lately, at most this many, dropped whole when the store changes.
const CACHE_ENTRIES: usize = 256;

type Manifests = HashMap<(SiteSlug, VersionNo), Arc<VersionManifest>>;

#[derive(Debug, Default)]
pub(crate) struct ManifestCache {
    inner: Mutex<(u64, Manifests)>,
}

impl ManifestCache {
    /// A version's manifest, from the cache while the store's generation holds. Call it
    /// off the async threads (it may read a file).
    pub(crate) fn get(
        &self,
        store: &dyn ArtifactStore,
        slug: &SiteSlug,
        v: VersionNo,
    ) -> Result<Option<Arc<VersionManifest>>, StoreError> {
        let generation = store.generation();
        {
            let mut c = self
                .inner
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if c.0 != generation {
                *c = (generation, HashMap::new());
            }
            if let Some(m) = c.1.get(&(slug.clone(), v)) {
                return Ok(Some(Arc::clone(m)));
            }
        }
        let Some(m) = store.manifest(slug, v)? else {
            return Ok(None);
        };
        let m = Arc::new(m);
        let mut c = self
            .inner
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if c.0 == generation {
            if c.1.len() >= CACHE_ENTRIES {
                c.1.clear();
            }
            c.1.insert((slug.clone(), v), Arc::clone(&m));
        }
        Ok(Some(m))
    }
}

/// What to serve: a version, where (its URL prefix, without a trailing `/`), and how.
#[derive(Debug, Clone)]
pub(crate) struct Site {
    pub manifest: Arc<VersionManifest>,
    pub prefix: String,
    pub surface: Surface,
    /// A numbered version's address never changes what it serves.
    pub immutable: bool,
}

/// A body fed chunk by chunk from a blocking thread.
struct ChannelBody {
    rx: tokio::sync::mpsc::Receiver<io::Result<Bytes>>,
}

impl http_body::Body for ChannelBody {
    type Data = Bytes;
    type Error = io::Error;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Bytes>, io::Error>>> {
        self.rx.poll_recv(cx).map(|o| o.map(|r| r.map(Frame::data)))
    }
}

/// Streams what `produce` writes, from a blocking thread, as a body.
pub(crate) fn stream_writer(
    produce: impl FnOnce(&mut dyn Write) -> io::Result<()> + Send + 'static,
) -> Body {
    struct Sender(tokio::sync::mpsc::Sender<io::Result<Bytes>>);
    impl Write for Sender {
        fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
            self.0
                .blocking_send(Ok(Bytes::copy_from_slice(buf)))
                .map_err(|_| io::Error::new(io::ErrorKind::BrokenPipe, "client went away"))?;
            Ok(buf.len())
        }
        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }
    let (tx, rx) = tokio::sync::mpsc::channel(8);
    tokio::task::spawn_blocking(move || {
        let err = tx.clone();
        let mut w = io::BufWriter::with_capacity(64 * 1024, Sender(tx));
        if let Err(e) = produce(&mut w).and_then(|()| w.flush()) {
            let _ = err.blocking_send(Err(e));
        }
    });
    Body::new(ChannelBody { rx })
}

/// Streams a blob from the store.
pub(crate) fn stream_blob(store: Arc<dyn ArtifactStore>, blob: BlobId, size: u64) -> Body {
    stream_writer(move |out| {
        let mut r = store.open_blob(&blob).map_err(io::Error::other)?.take(size);
        let mut buf = vec![0u8; 64 * 1024];
        loop {
            let n = r.read(&mut buf)?;
            if n == 0 {
                return Ok(());
            }
            out.write_all(&buf[..n])?;
        }
    })
}

/// A plain answer with the surface's headers.
pub(crate) fn plain(surface: Surface, status: StatusCode, text: &'static str) -> Response {
    let mut res = (status, text).into_response();
    finish(surface, &mut res);
    res
}

/// Never kept by a browser or a proxy: the hub's preview and a share link can be revoked
/// or rolled back, and must stop at once.
const PRIVATE: &str = "private, no-store";

fn finish(surface: Surface, res: &mut Response) {
    gate::apply(surface, res.headers_mut());
    res.extensions_mut().insert(ArtifactResponse);
    // Served as stored: a compressed copy would break the strong `ETag`.
    res.extensions_mut().insert(crate::compress::NoCompress);
    if surface != Surface::Dedicated {
        res.headers_mut()
            .insert(header::CACHE_CONTROL, HeaderValue::from_static(PRIVATE));
    } else if !res.headers().contains_key(header::CACHE_CONTROL) {
        res.headers_mut()
            .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    }
}

/// Text made safe to put inside HTML.
pub(crate) fn esc(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#39;"),
            c => out.push(c),
        }
    }
    out
}

/// A path segment written into a link.
fn href_seg(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

fn html_page(title: &str, body: &str) -> String {
    format!(
        "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>{}</title><style>body{{font:16px/1.6 system-ui,sans-serif;max-width:46rem;margin:2rem auto;padding:0 1rem;color:#1d1d1f;background:#fff}}pre,code{{font-family:ui-monospace,monospace;font-size:.9em}}pre{{overflow:auto;background:#f4f4f2;padding:.8rem;border-radius:6px}}img{{max-width:100%}}table{{border-collapse:collapse}}td,th{{border:1px solid #ddd;padding:.3rem .6rem}}@media (prefers-color-scheme:dark){{body{{color:#e8e6e0;background:#19191e}}pre{{background:#25252b}}a{{color:#7cc4ff}}}}</style></head><body>{body}</body></html>\n",
        esc(title)
    )
}

/// Serves `path` (still percent-encoded, starting with `/`) of `site`.
pub(crate) async fn respond(
    store: Arc<dyn ArtifactStore>,
    site: Site,
    path: &str,
    query: Option<&str>,
    req: &HeaderMap,
) -> Response {
    let m = Arc::clone(&site.manifest);
    let resolution = route::resolve(&m.files, &m.config, path, gate::wants_html(req));
    let raw = query.is_some_and(|q| q.split('&').any(|p| p == "raw" || p.starts_with("raw=")));
    let file = |p: &FilePath| m.files.get(p).cloned();
    let mut res = match resolution {
        Resolution::Redirect { status, location } => match redirect(&site, status, &location) {
            Some(r) => r,
            None => return plain(site.surface, StatusCode::NOT_FOUND, "Not found.\n"),
        },
        Resolution::Markdown(p) if !raw => {
            let Some(entry) = file(&p) else {
                return plain(site.surface, StatusCode::NOT_FOUND, "Not found.\n");
            };
            let s2 = Arc::clone(&store);
            let text = tokio::task::spawn_blocking(move || {
                let mut text = String::new();
                s2.open_blob(&entry.blob)
                    .ok()?
                    .take(entry.size)
                    .read_to_string(&mut text)
                    .ok()?;
                Some(text)
            })
            .await
            .ok()
            .flatten();
            match text {
                Some(text) => {
                    let title = if m.config.meta.title.is_empty() {
                        p.name().to_owned()
                    } else {
                        m.config.meta.title.clone()
                    };
                    let html = html_page(&title, &crate::markdown::render_artifact(&text));
                    let mut r = ([(header::CONTENT_TYPE, "text/html; charset=utf-8")], html)
                        .into_response();
                    headers_for(&site, &m, path, &mut r);
                    r
                }
                None => plain(site.surface, StatusCode::NOT_FOUND, "Not found.\n"),
            }
        }
        Resolution::Markdown(p) => match file(&p) {
            Some(entry) => serve_file(&store, &site, &entry, StatusCode::OK, path, req),
            None => StatusCode::NOT_FOUND.into_response(),
        },
        Resolution::File { path: p, status } => match file(&p) {
            Some(entry) => {
                let status = StatusCode::from_u16(status).unwrap_or(StatusCode::OK);
                serve_file(&store, &site, &entry, status, path, req)
            }
            None => (StatusCode::NOT_FOUND, "Not found.\n").into_response(),
        },
        Resolution::NotFound(Some(p)) => match file(&p) {
            Some(entry) => serve_file(&store, &site, &entry, StatusCode::NOT_FOUND, path, req),
            None => (StatusCode::NOT_FOUND, "Not found.\n").into_response(),
        },
        Resolution::Listing(dir) => {
            let mut body = format!("<h1>Index of /{}</h1><ul>", esc(&dir));
            if !dir.is_empty() {
                body.push_str("<li><a href=\"../\">../</a></li>");
            }
            for (name, folder) in route::listing(&m.files, &dir) {
                let slash = if folder { "/" } else { "" };
                let _ = std::fmt::Write::write_fmt(
                    &mut body,
                    format_args!(
                        "<li><a href=\"{}{slash}\">{}{slash}</a></li>",
                        href_seg(&name),
                        esc(&name)
                    ),
                );
            }
            body.push_str("</ul>");
            (
                [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
                html_page(&format!("/{dir}"), &body),
            )
                .into_response()
        }
        Resolution::NotFound(None) => (StatusCode::NOT_FOUND, "Not found.\n").into_response(),
    };
    finish(site.surface, &mut res);
    res
}

/// A redirect the site's config asks for, kept inside the site's prefix. Only a site on
/// its own domain may send a visitor elsewhere: the hub's preview and a share link never
/// redirect off themselves (None).
fn redirect(site: &Site, status: u16, location: &str) -> Option<Response> {
    let inside = location.starts_with('/') && !location.starts_with("//");
    if !inside && site.surface != Surface::Dedicated {
        return None;
    }
    let location = if inside {
        format!("{}{location}", site.prefix)
    } else {
        location.to_owned()
    };
    let status = StatusCode::from_u16(status).unwrap_or(StatusCode::TEMPORARY_REDIRECT);
    Some(match HeaderValue::from_str(&location) {
        Ok(v) => {
            let mut r = status.into_response();
            r.headers_mut().insert(header::LOCATION, v);
            r
        }
        Err(_) => StatusCode::NOT_FOUND.into_response(),
    })
}

/// The site's own headers for this path, from its config's closed list. Its
/// `Cache-Control` counts only on its own domain; elsewhere [`finish`] sets [`PRIVATE`].
fn headers_for(site: &Site, m: &VersionManifest, path: &str, res: &mut Response) {
    let decoded = mixtape_core::artifacts::percent_decode(path).unwrap_or_default();
    for (h, v) in m.config.headers_for(&decoded) {
        if site.surface != Surface::Dedicated && h.name() == "cache-control" {
            continue;
        }
        if let Ok(v) = HeaderValue::from_str(&v) {
            res.headers_mut().insert(h.name(), v);
        }
    }
    if !res.headers().contains_key(header::CACHE_CONTROL) {
        let cache = match (site.surface, site.immutable) {
            (Surface::Dedicated, true) => "public, max-age=31536000, immutable",
            (Surface::Dedicated, false) => "no-cache",
            _ => PRIVATE,
        };
        res.headers_mut()
            .insert(header::CACHE_CONTROL, HeaderValue::from_static(cache));
    }
}

fn serve_file(
    store: &Arc<dyn ArtifactStore>,
    site: &Site,
    entry: &FileEntry,
    status: StatusCode,
    path: &str,
    req: &HeaderMap,
) -> Response {
    let etag = format!("\"{}\"", entry.blob.hex());
    let matches = req
        .get(header::IF_NONE_MATCH)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.split(',').any(|t| t.trim() == etag || t.trim() == "*"));
    let mut res = if matches && status == StatusCode::OK {
        StatusCode::NOT_MODIFIED.into_response()
    } else {
        let mut r = Response::new(stream_blob(Arc::clone(store), entry.blob, entry.size));
        *r.status_mut() = status;
        let ct = if entry.mime.is_empty() {
            "application/octet-stream"
        } else {
            entry.mime.as_str()
        };
        if let Ok(v) = HeaderValue::from_str(ct) {
            r.headers_mut().insert(header::CONTENT_TYPE, v);
        }
        r.headers_mut()
            .insert(header::CONTENT_LENGTH, HeaderValue::from(entry.size));
        r
    };
    if let Ok(v) = HeaderValue::from_str(&etag) {
        res.headers_mut().insert(header::ETAG, v);
    }
    headers_for(site, &site.manifest, path, &mut res);
    res
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn escapes_and_link_segments() {
        assert_eq!(
            esc("<a href=\"x\">'&"),
            "&lt;a href=&quot;x&quot;&gt;&#39;&amp;"
        );
        assert_eq!(href_seg("a b?.html"), "a%20b%3F.html");
    }
}
